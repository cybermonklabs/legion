//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// InsertSupersession stores that result $1 replaces the earlier result $2, whichever issues recorded them.
const InsertSupersession = `insert into check_result_supersessions (later_result_id, earlier_result_id, reason, earlier_context, later_context, recorded_by)
	values ($1, $2, 'The gateway was repaired.', '{"branch":"main","environment":"old"}', '{"branch":"main","environment":"new"}', '{"kind":"user","id":"alice"}')`

// SeedSupersession runs InsertSupersession.
func SeedSupersession(t testing.TB, database *store.Store, later, earlier string) {
	t.Helper()
	SeedExec(t, database, "let result "+later+" replace "+earlier, InsertSupersession, later, earlier)
}

func SupersessionBody(earlier, reason string) map[string]any {
	return map[string]any{
		"supersedes": earlier, "reason": reason,
		"earlier_context": map[string]string{"branch": "main", "environment": "Original gateway"},
		"later_context":   map[string]string{"branch": "main", "environment": "Repaired gateway"},
	}
}

func RecordBranchResultAsPerson(t *testing.T, handler http.Handler, issue, person string, body map[string]any) displaymodel.CheckResult {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, ResultPath(issue), ResultFor(issue, body), person)
	if response.Code != http.StatusCreated {
		t.Fatalf("record result as %s: %d %s", person, response.Code, response.Body.String())
	}
	return DecodeBody[RecordedResult](t, response).Result
}
