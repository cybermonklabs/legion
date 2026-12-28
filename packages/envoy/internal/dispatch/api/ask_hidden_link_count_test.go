package api

import (
	"net/http"
	"testing"
)

// TestALinkToAHiddenQuestionReachesTheCountOfWhoeverSeesIt: the count of a question's references is
// stored, and a link marks it for a new count also where the person who types the link cannot see
// the question.
func TestALinkToAHiddenQuestionReachesTheCountOfWhoeverSeesIt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		unmarked bool
		want     int
	}{
		{name: "the link marks the count", want: 1},
		{name: "control without the mark", unmarked: true, want: 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			k := newKeptServers(t)
			handler := k.handlers[0]
			createReferenceAPIProject(t, handler, "OPEN")
			createReferenceAPIProject(t, handler, "VAULT")
			linking, asked := createReferenceAPIIssue(t, handler, "OPEN"), createReferenceAPIIssue(t, handler, "VAULT")
			ask := createIssueAsk(t, handler, asked.Key, "Which store?")
			target := "/api/v1/asks/" + ask
			requireCount := func(want int, when string) {
				t.Helper()
				body := k.read(handler, target, "alice")
				if count := askReadCount(t, body); count == nil || *count != want {
					t.Fatalf("%s the question's read answers %s, want a count of %d", when, body, want)
				}
				k.requireStored(ask, when)
			}
			seedExec(t, k.database, "make the question's project private", `update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`)
			awaitSettledDocuments(t, k.database)
			k.settle()
			requireCount(0, "before the link")
			if hidden := dispatchRequest(t, handler, http.MethodGet, target, nil, "bob"); hidden.Code != http.StatusNotFound {
				t.Fatalf("bob's read of the question: status=%d body=%s, want 404", hidden.Code, hidden.Body.String())
			}

			linked := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+linking.Key+"/comments", map[string]any{
				"body": "Waiting on dispatch://" + asked.Key + "/ask/" + ask + ".",
			}, "bob")
			if linked.Code != http.StatusCreated {
				t.Fatalf("bob's link to the question: status=%d body=%s", linked.Code, linked.Body.String())
			}
			if test.unmarked {
				k.asWorker(`delete from backlink_marks`)
				k.asWorker(`delete from backlink_pending`)
			}
			k.settle()
			requireCount(test.want, "after the link")
		})
	}
}
