package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// TestTheOneReadsAskAnswersThePriorityOfTheIssueAboveIt: an ask that waits on alice, on an issue
// with no priority of its own under a parent at P1, is an entry of her GET /api/v1/me/inbox whose
// ask row carries resolved_priority 1 and priority_from the parent, the values GET
// /api/v1/asks/open answers for the same ask: the one read's Ask rows climb to the nearest issue
// above with a priority (openAskRow, refs.IssuePriorityTerms) as the open asks' rows do, and leave
// neither at the issue's own priority, which is none.
func TestTheOneReadsAskAnswersThePriorityOfTheIssueAboveIt(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	createTestProject(t, handler, "PRIO")
	names := issueNames{}
	parent := fileNamed(t, handler, names, "Parent", "PRIO", "", new(1))
	child := fileNamed(t, handler, names, "Child", "PRIO", parent, nil)
	ask := createPersonAsk(t, handler, child, "bob", "Is the child ready?")
	want := resolvedWant{key: child, resolved: new(1), from: parent}

	open := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/open?project=PRIO", nil, "alice")
	if open.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/asks/open?project=PRIO: status=%d body=%s", open.Code, open.Body.String())
	}
	var listed *openAsk
	for _, row := range decodeBody[openAsksResponse](t, open).Asks {
		if row.ID == ask.ID {
			listed = &row
		}
	}
	if listed == nil {
		t.Fatalf("GET /api/v1/asks/open?project=PRIO lists no ask %s: %s", ask.ID, open.Body.String())
	}
	if listed.WaitingOnPerson != "alice" {
		t.Fatalf("the ask on %s waits on %q, want alice, whose inbox the one read answers", names.name(child), listed.WaitingOnPerson)
	}
	names.requireResolvedAs(t, "GET /api/v1/asks/open's ask on Child", want, listed.Priority, listed.ResolvedPriority, listed.PriorityFrom)

	entry, held := meInboxEntryOfNode(readMeInboxAs(t, handler, "alice", url.Values{"state": {myRepliesStateInbox}}), graphstore.KindAsk, ask.ID)
	if !held || entry.Ask == nil {
		t.Fatalf("alice's inbox holds the ask on %s as %+v (held %t), want its ask row", names.name(child), entry, held)
	}
	names.requireResolvedAs(t, "GET /api/v1/me/inbox's ask on Child", want, entry.Ask.Priority, entry.Ask.ResolvedPriority, entry.Ask.PriorityFrom)
}
