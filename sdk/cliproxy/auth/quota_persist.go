package auth

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/MoeForge/moego/json"
	log "github.com/sirupsen/logrus"
)

// cooldownStateStatusObserved marks a record that carries only a quota snapshot
// and no active cooldown. Saving snapshots lets quota-aware routing and the
// management quota view keep their data across restarts instead of relearning
// it from live traffic.
const cooldownStateStatusObserved = "observed"

// quotaObservationPersistInterval throttles observation saves: every upstream
// response refreshes the observation, but disk writes happen at most this often.
const quotaObservationPersistInterval = time.Minute

// observationSaveDueLocked reports whether an observation made at now may be saved
// immediately, and records the save when it may. Otherwise it schedules one trailing
// save for when the interval since the last save ends, so the last observation of a
// burst is not lost. At most one trailing save is pending. Caller holds m.mu.
func (m *Manager) observationSaveDueLocked(now time.Time) bool {
	if m.cooldownStore == nil {
		return false
	}
	elapsed := max(now.Sub(m.observationPersistedAt), 0)
	if elapsed >= quotaObservationPersistInterval {
		m.observationPersistedAt = now
		return true
	}
	if !m.observationSavePending {
		m.observationSavePending = true
		after := m.afterFunc
		if after == nil {
			after = func(d time.Duration, f func()) { time.AfterFunc(d, f) }
		}
		after(quotaObservationPersistInterval-elapsed, m.saveThrottledObservation)
	}
	return false
}

// saveThrottledObservation is the trailing save scheduled by observationSaveDueLocked.
func (m *Manager) saveThrottledObservation() {
	m.mu.Lock()
	m.observationSavePending = false
	m.observationPersistedAt = time.Now()
	m.mu.Unlock()
	m.persistCooldownStates(context.Background())
}

// withQuotaObservations attaches the credential's quota snapshot to the
// auth-level record, adding an observation-only record where no cooldown
// exists. Change detection does not use this, so a snapshot alone never
// triggers a save outside the MarkResult throttle.
func withQuotaObservations(auth *Auth, records []CooldownStateRecord) []CooldownStateRecord {
	if auth == nil || auth.ID == "" || auth.Disabled || auth.Status == StatusDisabled {
		return records
	}
	snapshot := auth.QuotaSnapshot.Clone()
	if snapshot.Provider == "" || snapshot.UpdatedAt.IsZero() {
		return records
	}
	for i := range records {
		if records[i].Model == "" {
			records[i].Snapshot = &snapshot
			return records
		}
	}
	records = append(records, CooldownStateRecord{
		Provider:  strings.TrimSpace(auth.Provider),
		AuthID:    auth.ID,
		AuthFile:  cooldownAuthFile(auth),
		Status:    cooldownStateStatusObserved,
		Snapshot:  &snapshot,
		UpdatedAt: auth.UpdatedAt,
	})
	sort.Slice(records, func(i, j int) bool {
		return records[i].Model < records[j].Model
	})
	return records
}

// carryQuotaSnapshot keeps the snapshot of existing on its updated auth, unless
// the credential now belongs to another account. It reports whether a snapshot
// was dropped, so the caller saves the state and a restart cannot restore it.
func carryQuotaSnapshot(auth, existing *Auth) bool {
	if !sameQuotaObservationAccount(existing, auth) {
		return existing.QuotaSnapshot.Provider != "" && auth.QuotaSnapshot.Provider == ""
	}
	incoming := auth.QuotaSnapshot
	auth.QuotaSnapshot = existing.QuotaSnapshot.Clone()
	auth.QuotaSnapshot.merge(incoming)
	return false
}

// restoreQuotaObservationLocked merges a saved snapshot into the auth. Per
// window the newest observation wins, so a live response after startup is
// kept, whatever the age of the saved windows. A legacy record that still
// carries quota.signals is converted once through the header parsers.
func (m *Manager) restoreQuotaObservationLocked(record CooldownStateRecord) bool {
	auth := m.auths[strings.TrimSpace(record.AuthID)]
	if auth == nil || auth.Disabled || auth.Status == StatusDisabled {
		return false
	}
	kind, ok := providerKindOf(auth.Provider)
	if !ok {
		return false
	}
	if record.Snapshot != nil && strings.TrimSpace(record.Model) == "" {
		saved := record.Snapshot.Clone()
		if saved.Provider != kind {
			return false
		}
		return auth.QuotaSnapshot.merge(saved)
	}
	obs, ok := legacyQuotaObservation(kind, record)
	if !ok {
		return false
	}
	return auth.QuotaSnapshot.apply(obs)
}

// UnmarshalJSON decodes the record. A snapshot that does not decode is dropped with a warning,
// so one bad record cannot block the restore of every credential.
func (r *CooldownStateRecord) UnmarshalJSON(data []byte) error {
	type plain CooldownStateRecord
	var record struct {
		plain
		Snapshot json.RawMessage `json:"snapshot"`
	}
	if err := json.Unmarshal(data, &record); err != nil {
		return err
	}
	record.plain.Snapshot = nil
	if len(record.Snapshot) > 0 && string(record.Snapshot) != "null" {
		var snapshot QuotaSnapshot
		if err := json.Unmarshal(record.Snapshot, &snapshot); err != nil {
			log.WithFields(log.Fields{"auth_id": record.AuthID, "provider": record.Provider}).
				Warnf("cooldown state: dropping quota snapshot that does not decode: %v", err)
		} else {
			record.plain.Snapshot = &snapshot
		}
	}
	*r = CooldownStateRecord(record.plain)
	return nil
}

// legacyQuotaObservation converts the raw quota signals of a record (one that
// carries no saved snapshot) into one observation. Claude,
// Codex, and xAI signals are canonical header names; a model-scoped record
// passes its model so Claude's 7d_oi becomes a scoped window. Devin keys go
// through devinLegacySignals. Legacy data is Source headers, so the first poll
// overrides it.
func legacyQuotaObservation(kind ProviderKind, record CooldownStateRecord) (QuotaObservation, bool) {
	if len(record.Quota.Signals) == 0 || record.Quota.ObservedAt.IsZero() {
		return QuotaObservation{}, false
	}
	headers := make(http.Header, len(record.Quota.Signals))
	for key, value := range record.Quota.Signals {
		headers.Set(key, value)
	}
	model := strings.TrimSpace(record.Model)
	observedAt := record.Quota.ObservedAt
	switch kind {
	case ProviderClaude:
		return claudeHeadersObservation(headers, model, observedAt)
	case ProviderCodex:
		return codexHeadersObservation(headers, model, observedAt)
	case ProviderXAI:
		obs, ok := xaiBillingHeadersObservation(headers, observedAt)
		if !ok {
			return QuotaObservation{}, false
		}
		obs.Source = SourceHeaders
		obs.Sections = nil
		for i := range obs.Windows {
			obs.Windows[i].Source = SourceHeaders
		}
		return obs, true
	case ProviderDevin:
		obs, ok := devinLegacySignals(record.Quota.Signals, observedAt)
		if !ok {
			return QuotaObservation{}, false
		}
		obs.Sections = nil
		return obs, true
	default:
		return QuotaObservation{}, false
	}
}

// quotaObservationState is the quota snapshot bookkeeping embedded in Manager.
type quotaObservationState struct {
	// observationPersistedAt throttles saving passive quota observations; guarded by Manager.mu.
	observationPersistedAt time.Time
	// observationSavePending is true while a trailing save of a throttled observation is
	// scheduled; guarded by Manager.mu.
	observationSavePending bool
	// afterFunc schedules the trailing observation save; tests replace it.
	afterFunc func(time.Duration, func())
	// quotaPoll is the poll bookkeeping shared by the background loop and PollQuotaNow.
	quotaPoll quotaPollState
}

// restoreQuotaRecordLocked restores the quota snapshot of a saved record and
// refreshes the auth in snapshotsByID when it changed. It reports whether the
// record carries only an observation, so there is no cooldown to restore.
func (m *Manager) restoreQuotaRecordLocked(record CooldownStateRecord, snapshotsByID map[string]*Auth) bool {
	if m.restoreQuotaObservationLocked(record) {
		if auth := m.auths[strings.TrimSpace(record.AuthID)]; auth != nil {
			snapshotsByID[auth.ID] = auth.Clone()
		}
	}
	return record.Status == cooldownStateStatusObserved
}
