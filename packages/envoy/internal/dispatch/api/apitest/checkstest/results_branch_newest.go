//go:build testhooks

package checkstest

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

const BranchNewestC = "1d0adea3bdada61b2c393bfd3bff5888093cbe8d"

func AnnotateTestResult(t *testing.T, handler http.Handler, later, earlier string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/results/"+later+"/supersession",
		apitest.SupersessionBody(earlier, "The second measurement repeats the check after a change to its environment."), "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("annotate the result: %d %s", response.Code, response.Body.String())
	}
}
