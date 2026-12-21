package executor

import (
	"strings"
	"testing"
)

// Fork, temporary: Opus 5.6 and Sonnet 5.6 get the 5.5 request shape. Without
// this, the "claude-sonnet-5-" prefix made Sonnet 5.6 look like Sonnet 5.
func TestForkClaude56ModelsFollowTheir55Family(t *testing.T) {
	for _, model := range []string{"claude-opus-5-6", "claude-opus-5-6[1m]", "Claude-Opus-5-6", "anthropic/claude-opus-5-6"} {
		if !isClaudeOpus55Model(model) {
			t.Fatalf("isClaudeOpus55Model(%q) = false, want true", model)
		}
	}
	for _, model := range []string{"claude-sonnet-5-6", "claude-sonnet-5-6-20261201", "claude-sonnet-5-6[1m]"} {
		if !isClaudeSonnet55Model(model) {
			t.Fatalf("isClaudeSonnet55Model(%q) = false, want true", model)
		}
		if isClaudeSonnet5Model(model) {
			t.Fatalf("isClaudeSonnet5Model(%q) = true, want false", model)
		}
		betas := claudeCodeCLIBetas([]byte(`{"model":"`+model+`"}`), nil, false)
		want := claudeCodeCLIBetas([]byte(`{"model":"claude-sonnet-5-5"}`), nil, false)
		if betas != want {
			t.Fatalf("claudeCodeCLIBetas(%s) = %q, want the Sonnet 5.5 betas %q", model, betas, want)
		}
	}
	if isClaudeOpus55Model("claude-opus-5-60") || isClaudeSonnet55Model("claude-sonnet-5-60") {
		t.Fatal("a longer version number must not match 5.6")
	}
	opus := claudeCodeCLIBetas([]byte(`{"model":"claude-opus-5-6"}`), nil, false)
	if want := claudeCodeCLIBetas([]byte(`{"model":"claude-opus-5-5"}`), nil, false); opus != want || strings.TrimSpace(opus) == "" {
		t.Fatalf("claudeCodeCLIBetas(opus 5.6) = %q, want the Opus 5.5 betas %q", opus, want)
	}
}
