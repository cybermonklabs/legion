package api

import (
	"net/http"
	"testing"
	"time"
)

//nolint:paralleltest // it holds the read to a wall-clock budget, the route's 2 s (referencesClosureBound), which the package's parallel tests would share the machine with.
func TestV2IssueReferencesRefuseAtTheClosureBound(t *testing.T) {
	handler, database, _ := newTestServer(t, testServerOptions{graphTestOptions: graphTestOptions{referencesBound: referencesClosureBound}})
	createReferenceAPIProject(t, handler, "CORE")
	issue := createReferenceAPIIssue(t, handler, "CORE")
	target := "/api/v2/issues/" + issue.Key + "/references"
	if response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("v2 references before the lock: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	holdLock(t, database, "lock table refs in access exclusive mode")
	started := time.Now()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	took := time.Since(started)
	if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "REFERENCES_TIMEOUT" {
		t.Fatalf("v2 references past the bound = %d %s, want 503 REFERENCES_TIMEOUT", response.Code, code)
	}
	if took < referencesClosureBound-time.Millisecond || took > referencesClosureBound+3*time.Second {
		t.Errorf("v2 references past the bound answered after %s, want about its %s bound", took, referencesClosureBound)
	}
}
