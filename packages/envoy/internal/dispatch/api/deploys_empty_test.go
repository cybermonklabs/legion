package api

import (
	"encoding/json"
	"net/http"
	"testing"
)

// TestARepositoryWithNoDeployListsAnEmptyList: both versions of GET deploys answer a repository
// that has recorded no deploy with an empty list, not null, which a client reads as no list.
func TestARepositoryWithNoDeployListsAnEmptyList(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	for version, member := range map[string]string{"v1": "deploys", "v2": "items"} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/deploys?repo=acme%2Fwidgets", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/%s/deploys: %d %s", version, response.Code, response.Body)
		}
		if got := decodeBody[map[string]json.RawMessage](t, response)[member]; string(got) != "[]" {
			t.Errorf("GET /api/%s/deploys answered %s %s, want []: %s", version, member, got, response.Body)
		}
	}
}
