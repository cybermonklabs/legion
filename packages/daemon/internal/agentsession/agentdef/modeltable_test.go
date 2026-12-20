package agentdef

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
)

// TestTheModelTableReadsEachModelsEntry reads the model table under testdata, in the form a
// deployment's configuration writes it, by its path. Every key of a model reaches its entry, a key
// the table omits leaves its default (an unknown window, no remote compaction), and each role
// resolves, in order and at its effort, to models the table lists. A copy with a misspelled key, an
// api agentloop does not call, or a provider with no api is refused when it is read.
func TestTheModelTableReadsEachModelsEntry(t *testing.T) {
	t.Parallel()
	fixture := filepath.Join("testdata", "models.yml")
	mt, err := ReadModelTable(fixture)
	if err != nil {
		t.Fatal(err)
	}
	d := mt.Deployment()
	if p := d.Providers["anthropic"]; p.API != agentloop.AnthropicMessages || p.Account != "legion" || p.APIVersion != "2023-06-01" ||
		p.TokenFile != "/run/legion/anthropic-token" || p.BaseURL != "http://127.0.0.1:1" {
		t.Errorf("anthropic's provider %+v", p)
	}
	if p := d.Providers["openai-codex"]; p.API != agentloop.OpenAIResponses {
		t.Errorf("openai-codex's provider %+v", p)
	}
	want := ModelEntry{Price: agentloop.Price{Input: 1.25, Output: 10, CacheWrite: 1.5, CacheRead: 0.125},
		Vision: true, ImageLimit: 50, RemoteCompaction: true, ContextWindow: 922000}
	if got := d.Entry(Route{Provider: "openai-codex", Model: "gpt-6.1-sol"}); got != want {
		t.Errorf("gpt-6.1-sol's entry %+v; want every key the table writes: %+v", got, want)
	}
	if opus := d.Entry(Route{Provider: "anthropic", Model: "claude-opus-5"}); opus.ContextWindow != 0 || opus.RemoteCompaction || !opus.Vision {
		t.Errorf("claude-opus-5's entry %+v; want vision, an unknown window and no remote compaction", opus)
	}
	for role := range d.Roles {
		routes, err := d.Resolve(Definition{Name: "fixture", Models: []string{"@" + role}})
		if err != nil {
			t.Errorf("role %s: %v", role, err)
			continue
		}
		for _, r := range routes {
			if _, listed := d.Providers[r.Provider].Models[r.Model]; !listed {
				t.Errorf("role %s resolves to %s, which the table does not list", role, r)
			}
		}
	}
	plan, err := d.Resolve(Definition{Name: "fixture", Models: []string{"@plan"}})
	if wantPlan := []Route{{"anthropic", "claude-opus-5", "max"}, {"openai-codex", "gpt-6.1-sol", "xhigh"}}; err != nil || !slices.Equal(plan, wantPlan) {
		t.Errorf("plan resolves to %v, %v; want %v", plan, err, wantPlan)
	}

	text, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, old, new, refusal string }{
		{"a misspelled key", "context_window: 922000", "context_windw: 922000", "context_windw"},
		{"an api agentloop does not call", "api: openai-responses", "api: openai-respones", "openai-respones"},
		{"a provider with no api", "    api: openai-responses\n", "", "openai-codex names no api"},
	} {
		changed := strings.Replace(string(text), tc.old, tc.new, 1)
		if changed == string(text) {
			t.Fatalf("%s: the fixture holds no %q to change", tc.name, tc.old)
		}
		path := filepath.Join(t.TempDir(), "models.yml")
		if err := os.WriteFile(path, []byte(changed), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadModelTable(path); err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("%s reads as %v; want a refusal naming %q", tc.name, err, tc.refusal)
		}
	}
}
