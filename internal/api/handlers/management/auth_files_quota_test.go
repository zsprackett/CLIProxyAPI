package management

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	internallogging "github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func observedCodexAuth(t *testing.T, provider string) *coreauth.Auth {
	t.Helper()
	auth := &coreauth.Auth{Provider: provider}
	auth.QuotaSnapshot.ObserveResponseHeaders("codex", "", http.Header{
		"X-Codex-Primary-Used-Percent":   []string{"51"},
		"X-Codex-Primary-Window-Minutes": []string{"10080"},
		"X-Codex-Plan-Type":              []string{"pro"},
	}, time.Unix(10, 0))
	if auth.QuotaSnapshot.IsZero() {
		t.Fatal("test fixture produced an empty snapshot")
	}
	return auth
}

func TestQuotaSnapshotPayloadOmitsUnsupportedProviders(t *testing.T) {
	for _, provider := range []string{"grok", "gemini", "gemini-interactions", "openai", "openai-compatibility", "plugin-provider"} {
		got := quotaSnapshotPayload(observedCodexAuth(t, provider))
		if !got.IsZero() {
			t.Fatalf("provider %q returned a snapshot: %#v", provider, got)
		}
	}
	if got := quotaSnapshotPayload(nil); !got.IsZero() {
		t.Fatalf("nil auth returned a snapshot: %#v", got)
	}
}

func TestQuotaSnapshotPayloadServesSupportedProviderWindows(t *testing.T) {
	got := quotaSnapshotPayload(observedCodexAuth(t, "codex"))
	if got.Provider != coreauth.ProviderCodex || len(got.Windows) != 1 || got.Windows[0].ID != "primary" {
		t.Fatalf("snapshot = %#v, want the codex primary window", got)
	}
	if used, known := got.Windows[0].Used.Get(); !known || used != 51 {
		t.Fatalf("primary used = %v (known %t), want 51", used, known)
	}
}

func TestQuotaSnapshotPayloadExcludesCooldownState(t *testing.T) {
	auth := observedCodexAuth(t, "codex")
	auth.Quota = coreauth.QuotaState{
		Exceeded:      true,
		Reason:        "credential_quota",
		NextRecoverAt: time.Unix(20, 0),
		BackoffLevel:  3,
	}
	raw, errMarshal := json.Marshal(quotaSnapshotPayload(auth))
	if errMarshal != nil {
		t.Fatal(errMarshal)
	}
	var payload map[string]any
	if errUnmarshal := json.Unmarshal(raw, &payload); errUnmarshal != nil {
		t.Fatal(errUnmarshal)
	}
	for _, leaked := range []string{"exceeded", "reason", "next_recover_at", "backoff_level"} {
		if _, ok := payload[leaked]; ok {
			t.Fatalf("cooldown field %q leaked: %#v", leaked, payload)
		}
	}
}

func listAuthFilesEntries(t *testing.T, h *Handler, path string, v8 bool) []map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = httptest.NewRequest(http.MethodGet, path, nil)
	if v8 {
		ctx.Set(ConfigV8ContextKey, true)
	}
	h.ListAuthFiles(ctx)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Files []map[string]any `json:"files"`
	}
	if errDecode := json.Unmarshal(rec.Body.Bytes(), &payload); errDecode != nil {
		t.Fatal(errDecode)
	}
	return payload.Files
}

func TestListAuthFilesServesQuotaSnapshotOnV8Only(t *testing.T) {
	t.Setenv("MANAGEMENT_PASSWORD", "")
	manager := coreauth.NewManager(nil, nil, nil)
	cfg := &config.Config{AuthDir: t.TempDir()}
	manager.SetConfig(cfg)
	auth := observedCodexAuth(t, "codex")
	auth.ID, auth.Index = "codex-a", "index-a"
	auth.Attributes = map[string]string{"runtime_only": "true"}
	registerAuthForLookupTest(t, manager, auth)
	h := NewHandlerWithoutConfigFilePath(cfg, manager)

	v8 := listAuthFilesEntries(t, h, "/v8/management/credentials", true)
	if len(v8) != 1 {
		t.Fatalf("v8 files = %+v", v8)
	}
	snapshot, _ := v8[0]["quota_snapshot"].(map[string]any)
	if snapshot["provider"] != "codex" {
		t.Fatalf("v8 listing must carry quota_snapshot: %+v", v8[0])
	}
	// The upstream raw observation stays next to the snapshot.
	if _, ok := v8[0]["quota"].(map[string]any); !ok {
		t.Fatalf("v8 listing must keep the upstream quota observation: %+v", v8[0])
	}

	v0 := listAuthFilesEntries(t, h, "/v0/management/auth-files", false)
	if len(v0) != 1 {
		t.Fatalf("v0 files = %+v", v0)
	}
	if _, ok := v0[0]["quota_snapshot"]; ok {
		t.Fatalf("v0 listing must not gain quota_snapshot: %+v", v0[0])
	}
}

func TestQuotaSnapshotPayloadIsACopy(t *testing.T) {
	auth := observedCodexAuth(t, "codex")
	got := quotaSnapshotPayload(auth)
	got.Windows[0].LimitReached = true
	if auth.QuotaSnapshot.Windows[0].LimitReached {
		t.Fatal("mutating the payload changed the auth snapshot")
	}
}

func TestAuthFileEntryRetainsQuotaObservationAcrossFileDisableAndReenable(t *testing.T) {
	ctx := coreauth.WithSkipPersist(context.Background())
	authDir := t.TempDir()
	fileName := "claude-quota-disable.json"
	filePath := filepath.Join(authDir, fileName)

	writeSnapshot := func(raw string, disabled bool, status coreauth.Status) *coreauth.Auth {
		t.Helper()
		if errWrite := os.WriteFile(filePath, []byte(raw), 0o600); errWrite != nil {
			t.Fatalf("write auth file: %v", errWrite)
		}
		a := &coreauth.Auth{
			ID:       fileName,
			FileName: fileName,
			Provider: "claude",
			Disabled: disabled,
			Status:   status,
			Attributes: map[string]string{
				coreauth.AttributePath: filePath,
			},
			Metadata: map[string]any{
				"type":          "claude",
				"email":         "alice@example.com",
				"access_token":  "tok-1",
				"refresh_token": "rt-1",
				"disabled":      disabled,
			},
		}
		a.BindFileSnapshot(filePath, []byte(raw))
		return a
	}

	manager := coreauth.NewManager(nil, nil, nil)
	if _, errRegister := manager.Register(ctx, writeSnapshot(
		`{"type":"claude","email":"alice@example.com","access_token":"tok-1","refresh_token":"rt-1","disabled":false}`,
		false,
		coreauth.StatusActive,
	)); errRegister != nil {
		t.Fatalf("Register() error = %v", errRegister)
	}

	reqCtx := internallogging.WithResponseHeadersHolder(ctx)
	internallogging.SetResponseHeaders(reqCtx, http.Header{
		"Anthropic-Ratelimit-Unified-Status":         []string{"allowed"},
		"Anthropic-Ratelimit-Unified-5h-Utilization": []string{"0.61"},
	})
	manager.MarkResult(reqCtx, coreauth.Result{
		AuthID:   fileName,
		Provider: "claude",
		Model:    "claude-sonnet-4-6",
		Success:  true,
	})

	h := NewHandlerWithoutConfigFilePath(&config.Config{AuthDir: authDir}, manager)
	assertQuota := func(stage string, wantDisabled bool) {
		t.Helper()
		current, ok := manager.GetByID(fileName)
		if !ok || current == nil {
			t.Fatalf("%s: auth missing", stage)
		}
		entry := h.buildAuthFileEntryLocked(current, authFileQuotaContext{})
		if entry == nil {
			t.Fatalf("%s: buildAuthFileEntryLocked returned nil", stage)
		}
		if entry["disabled"] != wantDisabled {
			t.Fatalf("%s: disabled = %v, want %v", stage, entry["disabled"], wantDisabled)
		}
		quotaPayload, okQuota := entry["quota"].(gin.H)
		if !okQuota {
			t.Fatalf("%s: unexpected quota payload type %T: %#v", stage, entry["quota"], entry["quota"])
		}
		if _, hasObservedAt := quotaPayload["observed_at"]; !hasObservedAt {
			t.Fatalf("%s: quota.observed_at missing: %#v", stage, quotaPayload)
		}
		signals, _ := quotaPayload["signals"].(map[string]string)
		if signals["Anthropic-Ratelimit-Unified-5h-Utilization"] != "0.61" {
			t.Fatalf("%s: quota.signals = %#v, want 5h utilization 0.61", stage, signals)
		}
	}

	if _, errDisable := manager.Update(ctx, writeSnapshot(
		`{"type":"claude","email":"alice@example.com","access_token":"tok-1","refresh_token":"rt-1","disabled":true}`,
		true,
		coreauth.StatusDisabled,
	)); errDisable != nil {
		t.Fatalf("Update(disable) error = %v", errDisable)
	}
	assertQuota("after disable", true)

	if _, errReenable := manager.Update(ctx, writeSnapshot(
		`{"type":"claude","email":"alice@example.com","access_token":"tok-1","refresh_token":"rt-1","disabled":false}`,
		false,
		coreauth.StatusActive,
	)); errReenable != nil {
		t.Fatalf("Update(re-enable) error = %v", errReenable)
	}
	assertQuota("after re-enable", false)
}
