package agentdef

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"gopkg.in/yaml.v3"
)

// TestTheModelTableReadsEachModelsEntry reads the model table under testdata, in the form a
// deployment's configuration writes it, by its path. Every key of a model reaches its entry, and
// tool_changes its agentloop model too; a key the table omits leaves its default (an unknown
// window, no remote compaction, no tool changes), and each role resolves, in order and at its
// effort, to models the table lists. A copy with a misspelled key, an api agentloop does not call,
// or a provider with no api is refused when it is read; the last two are refused too when the
// table is decoded inside another configuration, as harness.models is.
func TestTheModelTableReadsEachModelsEntry(t *testing.T) {
	t.Parallel()
	fixture := filepath.Join("testdata", "models.yml")
	mt, err := ReadModelTable(fixture)
	if err != nil {
		t.Fatal(err)
	}
	d, err := mt.Deployment()
	if err != nil {
		t.Fatal(err)
	}
	if p := d.Providers["anthropic"]; p.API != agentloop.AnthropicMessages || p.Account != "legion" || p.APIVersion != "2023-06-01" ||
		p.TokenFile != "/run/legion/anthropic-token" || p.BaseURL != "http://127.0.0.1:1" {
		t.Errorf("anthropic's provider %+v", p)
	}
	if p := d.Providers["openai-codex"]; p.API != agentloop.OpenAIResponses {
		t.Errorf("openai-codex's provider %+v", p)
	}
	want := ModelEntry{Price: agentloop.Price{Input: 1.25, Output: 10, CacheWrite: 1.5, CacheRead: 0.125},
		Vision: true, ImageLimit: 50, RemoteCompaction: true, ContextWindow: 922000, OutputLimit: 32000,
		OutputTokens: 16000, ThinkingTokens: 32000}
	if got := d.Entry(Route{Provider: "openai-codex", Model: "gpt-6.1-sol"}); got != want {
		t.Errorf("gpt-6.1-sol's entry %+v; want every key the table writes, and no tool changes: %+v", got, want)
	}
	if opus := d.Entry(Route{Provider: "anthropic", Model: "claude-opus-5"}); opus.ContextWindow != 0 ||
		opus.OutputLimit != 0 || opus.OutputTokens != 0 || opus.ThinkingTokens != 0 || opus.RemoteCompaction || !opus.ToolChanges || !opus.Vision {
		t.Errorf("claude-opus-5's entry %+v; want vision, tool changes, unknown token limits and no remote compaction", opus)
	}
	for model, takes := range map[Route]bool{{Provider: "anthropic", Model: "claude-opus-5"}: true, {Provider: "openai-codex", Model: "gpt-6.1-sol"}: false} {
		if m, err := d.Model(model); err != nil || m.ToolChanges != takes {
			t.Errorf("%s's agentloop model %+v, %v; want ToolChanges %t", model, m, err, takes)
		}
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
	for _, tc := range []struct {
		name, old, new, refusal string
		inConfig                bool
	}{
		{"a misspelled key", "context_window: 922000", "context_windw: 922000", "context_windw", false},
		{"a negative output limit", "output_limit: 32000", "output_limit: -1", "output_limit", true},
		{"a negative thinking budget", "thinking_tokens: 32000", "thinking_tokens: -1", "token allowances must be", true},
		{"an api agentloop does not call", "api: openai-responses", "api: openai-respones", "openai-respones", true},
		{"a provider with no api", "    api: openai-responses\n", "", "openai-codex names no api", true},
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
		if !tc.inConfig {
			continue
		}
		var config struct {
			Models *ModelTable `yaml:"models"`
		}
		nested := "models:\n  " + strings.ReplaceAll(strings.TrimSuffix(changed, "\n"), "\n", "\n  ") + "\n"
		err := yaml.Unmarshal([]byte(nested), &config)
		if err == nil {
			if config.Models == nil {
				t.Fatalf("%s: the configuration decoded no model table", tc.name)
			}
			_, err = config.Models.Deployment()
		}
		if err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("%s inside a configuration gives %v; want a refusal naming %q", tc.name, err, tc.refusal)
		}
	}
}
