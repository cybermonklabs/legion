//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// RequireAskCompared requires the answer of an ask create's dry run that passed every check: 200 with
// the verdict of the comparison that follows the checks, one that refused nothing. A test server
// compares nothing unless its options give it a model, so its verdict is not_made.
func RequireAskCompared(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	var verdict struct {
		ID      string `json:"id"`
		Outcome string `json:"outcome"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &verdict) != nil || verdict.ID == "" ||
		(verdict.Outcome != "passed" && verdict.Outcome != "not_made") {
		t.Fatalf("%s: status=%d body=%s, want 200 with the verdict of a comparison that refused nothing", what, response.Code, response.Body.String())
	}
}
