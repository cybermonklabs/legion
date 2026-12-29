package api

import (
	"net/http"
	"strings"
	"testing"
)

func TestCodegraphEngineRegistrationRequiresConfiguredBuckets(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{admins: []string{"alice"}, codegraphOwnerProject: "CGB"})
	createTestProject(t, handler, "CGB")
	path := "/api/v1/codegraph-engine/registration?hash=" + strings.Repeat("a", 64) + "&test=false"
	answer := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if answer.Code != http.StatusServiceUnavailable {
		t.Fatalf("registration without configured production buckets = %d %s, want 503", answer.Code, answer.Body)
	}
}
