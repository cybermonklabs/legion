//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func AmbiguousCandidates(t *testing.T, handler http.Handler, target string, bearer, trees bool) []refs.Candidate {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	if bearer {
		request.Header.Set("Authorization", "Bearer agent-token")
	} else {
		request.Header.Set("X-Dispatch-User", "alice")
	}
	if trees {
		request.Header.Set("Dispatch-Trees", "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusConflict {
		t.Fatalf("GET %s (trees=%v): status=%d body=%s, want 409", target, trees, response.Code, response.Body.String())
	}
	answer := apitest.DecodeBody[core.AmbiguousIDErrorForTest](t, response)
	if answer.Code != contracts.IDAmbiguous || len(answer.Candidates) != 2 {
		t.Fatalf("GET %s (trees=%v) = %+v, want %s with the two items the prefix names", target, trees, answer, contracts.IDAmbiguous)
	}
	return answer.Candidates
}
