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
// image and compaction support and context window, with an omitted window unknown (0), and the
// dev box's models.yml fills a window the table leaves unknown, never one it sets.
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
	if p := d.Providers["gw"]; p.API != agentloop.AnthropicMessages || p.Account != "team-a" || p.APIVersion != "2023-06-01" {
		t.Errorf("gw's provider %+v", p)
	}
	if routes, err := d.Resolve(Definition{Name: "a", Models: []string{"@plan"}}); err != nil || len(routes) != 1 || routes[0] != (Route{"gw", "big", "high"}) {
		t.Errorf("the table's plan role resolves to %v, %v", routes, err)
	}

	omp := []byte(`providers:
  oc:
    compat: {supportsPromptCacheBreakpoints: false}
    modelOverrides:
      gpt-x: {contextWindow: 922000}
      gpt-y: {contextWindow: 1}
    models:
      - id: unlisted
        contextWindow: 5
  gw:
    models:
      - id: small
        contextWindow: 100000
`)
	if err := d.FillContextWindows(omp); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		route Route
		want  int
	}{
		{Route{Provider: "oc", Model: "gpt-x"}, 922000},
		{Route{Provider: "oc", Model: "gpt-y"}, 400000},
		{Route{Provider: "gw", Model: "small"}, 100000},
		{Route{Provider: "gw", Model: "big"}, 200000},
	} {
		if got := d.Entry(tc.route).ContextWindow; got != tc.want {
			t.Errorf("%s's window after the dev box's models.yml: %d; want %d", tc.route, got, tc.want)
		}
	}
	if _, listed := d.Providers["oc"].Models["unlisted"]; listed {
		t.Error("the dev box's models.yml added a model the table does not list")
	}

	if err := os.WriteFile(path, []byte(strings.Replace(table, "context_window: 200000", "context_windw: 200000", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadModelTable(path); err == nil || !strings.Contains(err.Error(), "context_windw") {
		t.Errorf("a misspelled key reads as %v; want a refusal naming it", err)
	}
}

// TestTheDevBoxModelsFileGivesItsWindows reads the dev box's own models.yml by its path, beside the
// agent definitions, and fills the window of each model it names for a table that lists them all.
func TestTheDevBoxModelsFileGivesItsWindows(t *testing.T) {
	t.Parallel()
	path := filepath.Join(definitionsDir(t), "..", "models.yml")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		t.Skipf("UNKNOWN: no models.yml at %s, so none was read", path)
	}
	if err != nil {
		t.Fatal(err)
	}
	windows, err := ompContextWindows(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(windows) == 0 {
		t.Fatalf("%s names no model's contextWindow, so no window was read", path)
	}
	d := Deployment{Providers: map[string]Provider{}}
	for provider, models := range windows {
		entries := map[string]ModelEntry{}
		for id := range models {
			entries[id] = ModelEntry{}
		}
		d.Providers[provider] = Provider{Models: entries}
	}
	if err := d.FillContextWindows(data); err != nil {
		t.Fatal(err)
	}
	for provider, models := range windows {
		for id := range models {
			if w := d.Entry(Route{Provider: provider, Model: id}).ContextWindow; w <= 0 {
				t.Errorf("%s/%s: window %d after %s", provider, id, w, path)
			}
		}
	}
}
