package auth

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

// snapshotAccountManager holds one Claude file credential with a 90% five_hour
// window, saved to store. replace reloads its file with the given login.
func snapshotAccountManager(t *testing.T, store CooldownStateStore) (*Manager, func(email, token string, disabled bool) *Auth) {
	t.Helper()
	ctx := WithSkipPersist(context.Background())
	path := filepath.Join(t.TempDir(), "claude.json")
	m := NewManager(nil, nil, nil)
	m.SetCooldownStateStore(store)
	login := func(email, token string, disabled bool) *Auth {
		status := StatusActive
		if disabled {
			status = StatusDisabled
		}
		return bindIssue9316FileSnapshot(t, path, []byte(`{"type":"claude","email":"`+email+`","access_token":"`+token+`"}`), &Auth{
			ID:         "claude.json",
			Provider:   "claude",
			Status:     status,
			Disabled:   disabled,
			Attributes: map[string]string{AttributePath: path},
			Metadata:   map[string]any{"type": "claude", "email": email, "access_token": token, "refresh_token": "rt-" + token},
		})
	}
	first := login("alice@example.com", "tok-1", false)
	first.QuotaSnapshot.ObserveResponseHeaders("claude", "claude-sonnet-4-6", http.Header{
		"Anthropic-Ratelimit-Unified-5h-Status":      []string{"allowed"},
		"Anthropic-Ratelimit-Unified-5h-Utilization": []string{"0.9"},
		"Anthropic-Ratelimit-Unified-5h-Reset":       []string{"4102444800"},
	}, time.Now())
	if _, errRegister := m.Register(ctx, first); errRegister != nil {
		t.Fatal(errRegister)
	}
	m.persistCooldownStates(context.Background())
	return m, func(email, token string, disabled bool) *Auth {
		t.Helper()
		updated, errUpdate := m.Update(ctx, login(email, token, disabled))
		if errUpdate != nil {
			t.Fatal(errUpdate)
		}
		return updated
	}
}

func TestQuotaSnapshotIsDroppedWhenTheFileGetsAnotherAccount(t *testing.T) {
	store := NewFileCooldownStateStore(t.TempDir())
	_, replace := snapshotAccountManager(t, store)

	if got := replace("bob@example.com", "tok-2", false); len(got.QuotaSnapshot.Windows) != 0 {
		t.Errorf("another account inherited the snapshot: %+v", got.QuotaSnapshot.Windows)
	}

	// A restart before the new account's first observation must not bring it back.
	restarted := NewManager(nil, nil, nil)
	restarted.SetCooldownStateStore(store)
	if _, errRegister := restarted.Register(WithSkipPersist(context.Background()), &Auth{
		ID: "claude.json", Provider: "claude", Status: StatusActive,
		Metadata: map[string]any{"email": "bob@example.com", "access_token": "tok-2"},
	}); errRegister != nil {
		t.Fatal(errRegister)
	}
	if errRestore := restarted.RestoreCooldownStates(context.Background()); errRestore != nil {
		t.Fatal(errRestore)
	}
	got, _ := restarted.GetByID("claude.json")
	if len(got.QuotaSnapshot.Windows) != 0 {
		t.Errorf("restart restored the previous account's snapshot: %+v", got.QuotaSnapshot.Windows)
	}
}

func TestQuotaSnapshotSurvivesTokenRotationAndReenable(t *testing.T) {
	_, replace := snapshotAccountManager(t, NewFileCooldownStateStore(t.TempDir()))

	rotated := replace("Alice@example.com", "tok-2", false)
	headersTestAssertUsed(t, headersTestWindow(t, rotated.QuotaSnapshot, "five_hour"), 90)

	replace("alice@example.com", "tok-2", true)
	enabled := replace("alice@example.com", "tok-2", false)
	headersTestAssertUsed(t, headersTestWindow(t, enabled.QuotaSnapshot, "five_hour"), 90)
}
