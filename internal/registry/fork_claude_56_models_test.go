package registry

import (
	"testing"

	"github.com/MoeForge/moego/json"
)

func publishClaudeCatalogForTest(t *testing.T, claude []*ModelInfo) {
	t.Helper()
	original := getModels()
	t.Cleanup(func() {
		modelsCatalogStore.mu.Lock()
		modelsCatalogStore.data = original
		modelsCatalogStore.mu.Unlock()
	})
	refreshed := *original
	refreshed.Claude = claude
	payload, err := json.Marshal(&refreshed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := publishCatalogBytes(payload); err != nil {
		t.Fatalf("publish catalog: %v", err)
	}
}

func claudeModelsByID() map[string][]*ModelInfo {
	byID := make(map[string][]*ModelInfo)
	for _, model := range GetClaudeModels() {
		byID[model.ID] = append(byID[model.ID], model)
	}
	return byID
}

// A refreshed remote catalog without 5.6 still serves Opus 5.6 and Sonnet 5.6,
// with the 5.5 capabilities.
func TestForkClaude56ModelsAddedWhenCatalogLacksThem(t *testing.T) {
	publishClaudeCatalogForTest(t, []*ModelInfo{
		{ID: "claude-opus-5-5", Type: "claude", OwnedBy: "anthropic", DisplayName: "Claude Opus 5.5", ContextLength: 1000000, Thinking: &ThinkingSupport{Levels: []string{"low", "max"}}},
		{ID: "claude-sonnet-5-5", Type: "claude", OwnedBy: "anthropic", DisplayName: "Claude Sonnet 5.5", ContextLength: 1000000},
	})

	byID := claudeModelsByID()
	for id, want := range map[string]string{"claude-opus-5-6": "Claude Opus 5.6", "claude-sonnet-5-6": "Claude Sonnet 5.6"} {
		models := byID[id]
		if len(models) != 1 {
			t.Fatalf("%s entries = %d, want 1", id, len(models))
		}
		if models[0].DisplayName != want || models[0].Type != "claude" || models[0].ContextLength != 1000000 {
			t.Fatalf("%s = %+v, want the 5.5 entry under the 5.6 name", id, models[0])
		}
	}
	if opus := byID["claude-opus-5-6"][0]; opus.Thinking == nil || len(opus.Thinking.Levels) != 2 {
		t.Fatalf("claude-opus-5-6 thinking = %+v, want the Opus 5.5 levels", opus.Thinking)
	}
	if byID["claude-opus-5-5"][0].ID != "claude-opus-5-5" {
		t.Fatalf("the 5.5 entry changed: %+v", byID["claude-opus-5-5"][0])
	}
}

// Once upstream lists a 5.6 model, its entry is served as is and the clone is
// not added.
func TestForkClaude56ModelsKeepUpstreamEntry(t *testing.T) {
	publishClaudeCatalogForTest(t, []*ModelInfo{
		{ID: "claude-opus-5-5", Type: "claude", DisplayName: "Claude Opus 5.5"},
		{ID: "claude-opus-5-6", Type: "claude", DisplayName: "Upstream Opus 5.6", ContextLength: 2000000},
	})

	byID := claudeModelsByID()
	if models := byID["claude-opus-5-6"]; len(models) != 1 || models[0].DisplayName != "Upstream Opus 5.6" || models[0].ContextLength != 2000000 {
		t.Fatalf("claude-opus-5-6 = %+v, want only the upstream entry", models)
	}
	if models := byID["claude-sonnet-5-6"]; len(models) != 0 {
		t.Fatalf("claude-sonnet-5-6 = %+v, want none without a Sonnet 5.5 entry to clone", models)
	}
}
