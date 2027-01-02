package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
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
		keyed := func(endpoint string) map[string]string {
			return map[string]string{webSearchKindSetting: "parallel", webSearchKeyFileSetting: "/var/run/search/key", webSearchEndpointSetting: endpoint}
		}
		refusedWith(t, keyed("http://search.example"), webSearchEndpointSetting+`="http://search.example" is http to a host outside the cluster`)
		for _, endpoint := range []string{"https://search.example", "http://127.0.0.1:8089", "http://localhost:8089", "http://search.dispatch.svc"} {
			if got := resolveWith(t, keyed(endpoint)).WebSearch.Endpoint; got != endpoint {
				t.Errorf("Endpoint with a key file = %q, want %q kept", got, endpoint)
			}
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

// TestABlankSearchKeyFileSendsNoSearch holds the key file DISPATCH_WEB_SEARCH_KEY_FILE names to
// the rule that a search goes out only with a key: a key file that is empty, holds only blank
// lines, or is gone answers ErrUnavailable, which a run is told as no web search, and its service
// is asked nothing. The control is the same service with a key in the file, which it is asked.
func TestABlankSearchKeyFileSendsNoSearch(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	t.Cleanup(service.Close)
	for name, keyFile := range map[string]string{
		"empty": writeFile(t, "empty-key", ""),
		"blank": writeFile(t, "blank-key", " \n\n\t\n"),
		"gone":  filepath.Join(t.TempDir(), "no-key"),
	} {
		provider, err := newWebSearch(webSearchSettings{Kind: "parallel", Endpoint: service.URL, KeyFile: keyFile}, agentloop.Model{})
		if err != nil {
			t.Fatalf("build the search with the %s key file: %v", name, err)
		}
		if _, err := provider.Search(t.Context(), "the altitude an astrolabe measures"); !errors.Is(err, websearch.ErrUnavailable) {
			t.Errorf("a search with the %s key file = %v, want ErrUnavailable", name, err)
		}
	}
	if asked.Load() != 0 {
		t.Fatalf("a search with no key asked its service %d times, want never", asked.Load())
	}
	provider, err := newWebSearch(webSearchSettings{Kind: "parallel", Endpoint: service.URL,
		KeyFile: writeFile(t, "the-key", "the-key\n")}, agentloop.Model{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Search(t.Context(), "the altitude an astrolabe measures"); err != nil || asked.Load() != 1 {
		t.Fatalf("the control search with a key = %v, asked %d times; want one search", err, asked.Load())
	}
}
