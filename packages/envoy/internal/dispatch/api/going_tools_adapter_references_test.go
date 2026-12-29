package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestTheCandidateIssueReadRefusesTheReferencesArguments holds the candidate read of an issue to
// the issue read alone: where dispatch_read declares the references and offset arguments of the
// command's reads of an issue's links, a candidate read that names either is refused before it
// reads anything, as one that names a message, events or a view is.
func TestTheCandidateIssueReadRefusesTheReferencesArguments(t *testing.T) {
	t.Parallel()
	var calls int
	doer := candidateTestDoer(func(r *http.Request) (*http.Response, error) {
		calls++
		w := httptest.NewRecorder()
		http.NotFound(w, r)
		return w.Result(), nil
	})
	for _, args := range []string{
		`{"issue":"TEST-1","references":"in"}`,
		`{"issue":"TEST-1","references":"out","offset":50}`,
		`{"issue":"TEST-1","offset":0}`,
	} {
		if _, err := candidateReadForTest(t.Context(), doer, "dispatch_read", json.RawMessage(args)); err == nil {
			t.Errorf("dispatch_read admitted %s as a candidate read", args)
		}
	}
	if calls != 0 {
		t.Fatalf("refused candidate reads reached the doer %d times", calls)
	}
}
