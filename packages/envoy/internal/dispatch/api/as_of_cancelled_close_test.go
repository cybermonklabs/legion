package api

import (
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// TestTheListingAtACutNamesEachIssueWhoseNewestCloseThenIsCancelled: the issue listing at a cut
// gives cancelled_close_seq, the sequence of the issue's newest close at the cut where the issue was
// closed then and that close is a reasoned cancellation, and no such member where the newest close
// then was an ordinary one or where the issue was not closed then. Six children of one parent:
//   - cancelled, then reopened and closed as ordinary, all before the cut;
//   - moved to in progress and then cancelled before the cut, then reopened and closed as ordinary
//     after it;
//   - cancelled after the cut only;
//   - closed as ordinary only;
//   - cancelled once, then commented on before the cut;
//   - cancelled and reopened before the cut, then closed as ordinary after it.
//
// So the cut names the second and the fifth, each at its cancellation, and the present names the
// third and the fifth. The second's cancellation and the fifth's have different sequences, and the
// fifth's comment follows its cancellation, so the newest close is not the newest event. The managing
// parent's proven architect cancels with a reason alone: its close of the fifth without one answers
// 403 CLOSE_CALLER_FORBIDDEN and leaves it open, so its cancellation later closes it.
func TestTheListingAtACutNamesEachIssueWhoseNewestCloseThenIsCancelled(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
	managing := rig.provenSession(t, childStatusArchitect)
	cancel := func(t *testing.T, key string) int64 {
		t.Helper()
		wantClosed(t, managing.send(t, http.MethodPost, "/api/v2/issues/"+key+"/close", map[string]any{
			"request_id": uuid.NewString(), "expected_revision": issueLastSeq(t, rig.database, key),
			"reason": "The child will not deliver its work.",
		}), closeOutcomeClosed)
		return int64(newestCloseSeq(t, rig, key))
	}
	reopenAndClose := func(t *testing.T, key string) {
		t.Helper()
		setChildStatusAsPerson(t, rig, key, "in_progress")
		setChildStatusAsPerson(t, rig, key, "done")
	}
	children := map[string]string{}
	for _, name := range []string{"closed after its cancellation", "closed again after the cut", "cancelled after the cut", "closed", "cancelled", "reopened before the cut"} {
		children[name] = rig.issue(t, nil, parent, "todo")
	}
	reasonless := children["cancelled"]
	requireRefused(t, managing.send(t, http.MethodPost, "/api/v2/issues/"+reasonless+"/close", map[string]any{
		"request_id": uuid.NewString(), "expected_revision": issueLastSeq(t, rig.database, reasonless),
	}), http.StatusForbidden, "CLOSE_CALLER_FORBIDDEN")

	cancel(t, children["closed after its cancellation"])
	reopenAndClose(t, children["closed after its cancellation"])
	setChildStatusAsPerson(t, rig, children["closed again after the cut"], "in_progress")
	cancelledBeforeTheCut := cancel(t, children["closed again after the cut"])
	setChildStatusAsPerson(t, rig, children["closed"], "done")
	cancelledOnce := cancel(t, children["cancelled"])
	requireTaken(t, "comment on the cancelled child", rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+children["cancelled"]+"/comments",
		map[string]any{"body": "After the cancellation."}), http.StatusCreated)
	if commented := issueLastSeq(t, rig.database, children["cancelled"]); int64(commented) <= cancelledOnce {
		t.Fatalf("premise: the comment on %s left its last_seq at %d, want above its cancellation at %d", children["cancelled"], commented, cancelledOnce)
	}
	if cancelledBeforeTheCut == cancelledOnce {
		t.Fatalf("premise: the two cancellations the cut names have one sequence, %d", cancelledOnce)
	}
	cancel(t, children["reopened before the cut"])
	setChildStatusAsPerson(t, rig, children["reopened before the cut"], "in_progress")

	safeHorizon(t, rig.served)
	cut := databaseCut(t, rig.database)
	past := cut.Time().Add(time.Second)
	awaitDatabasePast(t, rig.database, past)
	awaitGoClockPast(t, "the issue writes", past)

	reopenAndClose(t, children["closed again after the cut"])
	cancelledAfterTheCut := cancel(t, children["cancelled after the cut"])
	setChildStatusAsPerson(t, rig, children["reopened before the cut"], "done")
	safeHorizon(t, rig.served)

	listed := func(t *testing.T, target string) map[string]int64 {
		t.Helper()
		response := rig.asPerson(t, http.MethodGet, target, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		named := map[string]int64{}
		for _, issue := range decodeBody[[]displaymodel.IssueSummary](t, response) {
			if issue.CancelledCloseSeq != 0 {
				named[issue.Key] = issue.CancelledCloseSeq
			}
		}
		return named
	}
	listing := "/api/v1/issues?project=" + brokerTestProject
	if got, want := listed(t, listing), map[string]int64{
		children["cancelled after the cut"]: cancelledAfterTheCut, children["cancelled"]: cancelledOnce,
	}; !maps.Equal(got, want) {
		t.Errorf("the present listing names %v with cancelled_close_seq, want %v", got, want)
	}
	if got, want := listed(t, withAsOf(t, listing, cut)), map[string]int64{
		children["closed again after the cut"]: cancelledBeforeTheCut, children["cancelled"]: cancelledOnce,
	}; !maps.Equal(got, want) {
		t.Errorf("the listing at the cut names %v with cancelled_close_seq, want %v: each issue closed at the cut whose newest close then is a cancellation, at that close's sequence", got, want)
	}
}
