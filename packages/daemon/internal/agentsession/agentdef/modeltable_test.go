package agentdef

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
)

const table = `providers:
  gw:
    api: anthropic-messages
    base_url: http://127.0.0.1:1
    token_file: /run/token
    account: team-a
    api_version: "2023-06-01"
    models:
      big:
        price: {input: 3, output: 15, cache_write: 3.75, cache_read: 0.3}
        vision: true
        image_limit: 20
        remote_compaction: true
        context_window: 200000
      small: {}
  oc:
    api: openai-responses
    base_url: http://127.0.0.1:2
    token_file: /run/token
    models:
      gpt-x: {}
      gpt-y: {context_window: 400000}
roles:
  plan: [gw/big:high]
`

// TestTheModelTableReadsEachModelsEntry reads a deployment's model table: each model's price,
// image and compaction support and context window, with an omitted window unknown (0).
func TestTheModelTableReadsEachModelsEntry(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "models.yml")
	if err := os.WriteFile(path, []byte(table), 0o600); err != nil {
		t.Fatal(err)
	}
	mt, err := ReadModelTable(path)
	if err != nil {
		t.Fatal(err)
	}
	d := mt.Deployment()
	big := d.Entry(Route{Provider: "gw", Model: "big"})
	if big.ContextWindow != 200000 || !big.Vision || big.ImageLimit != 20 || !big.RemoteCompaction ||
		big.Price != (agentloop.Price{Input: 3, Output: 15, CacheWrite: 3.75, CacheRead: 0.3}) {
		t.Errorf("gw/big's entry %+v", big)
	}
	if small := d.Entry(Route{Provider: "gw", Model: "small"}); small.ContextWindow != 0 {
		t.Errorf("gw/small names no window but reads %d", small.ContextWindow)
	}
	if y := d.Entry(Route{Provider: "oc", Model: "gpt-y"}); y.ContextWindow != 400000 {
		t.Errorf("oc/gpt-y's window %d; want 400000", y.ContextWindow)
	}
	if p := d.Providers["gw"]; p.API != agentloop.AnthropicMessages || p.Account != "team-a" || p.APIVersion != "2023-06-01" {
		t.Errorf("gw's provider %+v", p)
	}
	if routes, err := d.Resolve(Definition{Name: "a", Models: []string{"@plan"}}); err != nil || len(routes) != 1 || routes[0] != (Route{"gw", "big", "high"}) {
		t.Errorf("the table's plan role resolves to %v, %v", routes, err)
	}

	if err := os.WriteFile(path, []byte(strings.Replace(table, "context_window: 200000", "context_windw: 200000", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadModelTable(path); err == nil || !strings.Contains(err.Error(), "context_windw") {
		t.Errorf("a misspelled key reads as %v; want a refusal naming it", err)
	}
}

// TestTheFixtureModelTableGivesEachRoleAListedModel reads the model table under testdata, in the
// form a deployment's configuration writes it, by its path: every role resolves to models the table
// lists, each provider speaks an API agentloop calls, and each model's window is the one written,
// or unknown where none is.
func TestTheFixtureModelTableGivesEachRoleAListedModel(t *testing.T) {
	t.Parallel()
	mt, err := ReadModelTable(filepath.Join("testdata", "models.yml"))
	if err != nil {
		t.Fatal(err)
	}
	d := mt.Deployment()
	if len(d.Roles) == 0 || len(d.Providers) == 0 {
		t.Fatalf("the fixture table holds %d roles and %d providers, so nothing was read", len(d.Roles), len(d.Providers))
	}
	for name, p := range d.Providers {
		if p.API != agentloop.AnthropicMessages && p.API != agentloop.OpenAIResponses {
			t.Errorf("provider %s speaks %q", name, p.API)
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
	for _, tc := range []struct {
		route Route
		want  int
	}{
		{Route{Provider: "openai-codex", Model: "gpt-6.1-sol"}, 922000},
		{Route{Provider: "anthropic", Model: "claude-opus-5"}, 0},
	} {
		if got := d.Entry(tc.route).ContextWindow; got != tc.want {
			t.Errorf("%s's window %d; want %d", tc.route, got, tc.want)
		}
	}
}
