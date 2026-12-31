//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const (
	HeadX = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	HeadY = "b2c3d4e5f60718293a4b5c6d7e8f9012345678a1"
)

var CommitSetVersions = []string{"/api/v1", "/api/v2"}

func CommitSetPath(version, issue, id string) string {
	return version + "/issues/" + issue + "/steps/" + id + "/commit-set"
}

func PutCommits(t *testing.T, handler http.Handler, version, issue, id string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return SessionRequest(t, handler, http.MethodPut, CommitSetPath(version, issue, id), body)
}

func PutCommitsOK(t *testing.T, handler http.Handler, version, issue, id string, body any) model.StepRecord {
	t.Helper()
	response := PutCommits(t, handler, version, issue, id, body)
	if response.Code != http.StatusOK {
		t.Fatalf("write the commits of step %s of %s at %s: status=%d body=%s, want 200", id, issue, version, response.Code, response.Body.String())
	}
	return DecodeBody[model.StepRecord](t, response)
}
