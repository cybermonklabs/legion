package main

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/websearch"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	webSearchKindSetting: func(t *testing.T) {
		got := resolveWith(t, map[string]string{webSearchKindSetting: " parallel ",
			webSearchKeyFileSetting: "/var/run/search/key"}).WebSearch
		if got.Kind != "parallel" || got.KeyFile != "/var/run/search/key" {
			t.Errorf("WebSearch = %+v, want the trimmed kind and key file", got)
		}
		if got := resolveWith(t, nil).WebSearch; got != (webSearchSettings{}) {
			t.Errorf("WebSearch with nothing set = %+v, want no search", got)
		}
		refusedWith(t, map[string]string{webSearchKindSetting: "altavista"}, webSearchKindSetting+`="altavista" is no search service`)
		refusedWith(t, map[string]string{webSearchEndpointSetting: "https://search.example"}, webSearchKindSetting+" is required")
	},
	webSearchEndpointSetting: func(t *testing.T) {
		got := resolveWith(t, map[string]string{webSearchKindSetting: "parallel",
			webSearchEndpointSetting: " https://search.example/ "}).WebSearch.Endpoint
		if got != "https://search.example" {
			t.Errorf("Endpoint = %q, want the trimmed address", got)
		}
		for _, endpoint := range []string{"search.example", "ftp://search.example", "https://search.example?key=x", "https://user@search.example"} {
			refusedWith(t, map[string]string{webSearchKindSetting: "parallel", webSearchEndpointSetting: endpoint}, webSearchEndpointSetting)
		}
	},
	webSearchKeyFileSetting: func(t *testing.T) {
		got := resolveWith(t, map[string]string{webSearchKindSetting: "ceramic",
			webSearchKeyFileSetting: " /var/run/search/key "}).WebSearch.KeyFile
		if got != "/var/run/search/key" {
			t.Errorf("KeyFile = %q, want the trimmed path", got)
		}
		refusedWith(t, map[string]string{webSearchKeyFileSetting: "/var/run/search/key"}, webSearchKindSetting+" is required")
	},
})

// TestTheWebSearchIsBuiltFromItsSettings holds the server's start to the settings: no kind means
// no web search and no refusal, a kind that calls a service of its own needs a key file, and the
// kind that searches through the command bar's model needs that model group. The key is read on
// each search rather than at startup, so a rotation needs no restart.
func TestTheWebSearchIsBuiltFromItsSettings(t *testing.T) {
	t.Parallel()
	none, err := newWebSearch(webSearchSettings{}, agentloop.Model{})
	if none != nil || err != nil {
		t.Fatalf("no kind set built %v, %v; want no search and no refusal", none, err)
	}
	if _, err := newWebSearch(webSearchSettings{Kind: "parallel"}, agentloop.Model{}); err == nil {
		t.Error("a service of its own was built with no key file")
	}
	if _, err := newWebSearch(webSearchSettings{Kind: "model"}, agentloop.Model{}); err == nil {
		t.Error("the model's own search was built with no model group")
	}
	key := writeFile(t, "search-key", "the-key\n")
	provider, err := newWebSearch(webSearchSettings{Kind: "parallel", KeyFile: key}, agentloop.Model{})
	if provider == nil || err != nil {
		t.Fatalf("a configured search built %v, %v", provider, err)
	}
	model := agentloop.Model{ID: "the-deployment", Endpoint: agentloop.Endpoint{
		BaseURL: "https://model.example", Token: func(context.Context) (string, error) { return "model-key", nil }}}
	if provider, err := newWebSearch(webSearchSettings{Kind: "model"}, model); provider == nil || err != nil {
		t.Fatalf("the model's own search built %v, %v", provider, err)
	}
	if kinds := websearch.Kinds(); len(kinds) < 3 {
		t.Errorf("the build holds the kinds %v, want the services and the model's own", kinds)
	}
}
