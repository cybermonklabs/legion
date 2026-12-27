package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// foldRig is a child its current parent's proven architect may cancel by folding, with a
// cross-project grandchild beneath it, a second cross-project grandchild that is closed, and
// another team's root beneath nothing of this tree. A fold is a cancelled close: it records
// `disposition: cancelled` on its issue.closed event without setting the reasoned close's flag,
// which is why these cases drive the fold rather than only the reasoned close.
type foldRig struct {
	rig                                             *legionStatusRig
	parent, child, carrier, grandchild, closedGrand string
	outsider                                        string
	fold                                            map[string]any
	owner                                           legionCredential
}

func newFoldRig(t *testing.T) foldRig {
	t.Helper()
	// provenSessionsRigOn, not childStatusRigOn: the latter turns on the parent-status rule for
	// this project, and that rule refuses any close of an issue whose child is not done — so under
	// it a cancelled close can never have an open descendant to notify. Measured: with the rule
	// on, the fold of a child with an open cross-project grandchild answered 409
	// PARENT_STATUS_CONFLICT. The rule is per project, so the case that can fan out is the project
	// without it.
	rig := provenSessionsRigOn(t, resultsGitHubOptions(t, map[string]bool{closeRepo: true}, nil, "main", func(base, head string) (int, string) {
		if base == "main" && head == mergeCommit {
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "diverged"
	}))
	setDefaultRepository(t, rig.handler, brokerTestProject, closeRepo)
	seedProject(t, rig.brokerTokenRig, legionOtherProject, "Other")
	f := foldRig{rig: rig}
	f.parent = rig.issue(t, []string{"legion"}, "", "testing")
	f.child = rig.issue(t, nil, f.parent, "testing")
	f.carrier = rig.issue(t, nil, "", "in_progress")
	f.grandchild = rig.issueIn(t, legionOtherProject, f.child, "in_progress", "legion")
	f.closedGrand = rig.issueIn(t, legionOtherProject, f.child, "done")
	f.outsider = rig.issueIn(t, legionOtherProject, "", "in_progress", "legion")
	rig.publishRoles(t, f.parent, architectOf(childStatusArchitect))
	proof := closeRig{routeTour: &routeTour{handler: rig.handler, database: rig.database, served: rig.served}, issue: f.child}
	proof.approveVerification(t, checkStatesBlock("remaining-check", ciCheckOrdinary, "The command exits successfully."))
	proof.protectedMerge(t, 71)
	// The source's sequence is driven past every recipient's, as in the backlog cases: where the
	// two meet, a by_seq read from the recipient's row reads as correct.
	for range 4 {
		if moved := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+f.child, map[string]any{"title": rig.title()}); moved.Code != http.StatusOK {
			t.Fatalf("drive the sequence of %s: status=%d body=%s", f.child, moved.Code, moved.Body.String())
		}
	}
	f.fold = map[string]any{"status": "done", "folded_into": f.carrier, "fold_reason": "The carrier now holds the unfinished checks.",
		"expected_sequence": issueLastSeq(t, rig.database, f.child)}
	f.owner = rig.provenSession(t, childStatusArchitect)
	return f
}

func (f foldRig) foldChild(t *testing.T) {
	t.Helper()
	requireTaken(t, "the current parent's proven architect cancels the child by folding",
		f.owner.send(t, http.MethodPatch, "/api/v2/issues/"+f.child, f.fold), http.StatusOK)
}

// TestACancelledCloseByFoldFansOutToTheCrossProjectDescendants is the cancelled-close trigger,
// with the reach boundary beside it: another team's root and a closed grandchild are not notified.
func TestACancelledCloseByFoldFansOutToTheCrossProjectDescendants(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	if notices := stopNotices(t, f.rig); len(notices) != 0 {
		t.Fatalf("premise: the rig holds stop notifications %+v before the fold, want none", notices)
	}
	f.foldChild(t)

	// The premise of what follows: the write really was a cancelled close.
	payload := newestEventPayload[map[string]any](t, f.rig.database, "issue.closed", f.child)
	if mark, ok := payload["close"].(map[string]any); !ok || mark["disposition"] != "cancelled" {
		t.Fatalf("premise: the fold of %s recorded close %v, want disposition cancelled", f.child, payload["close"])
	}
	notices := stopNotices(t, f.rig)
	if got, want := reachedBy(notices), []string{f.grandchild}; !slices.Equal(got, want) {
		t.Fatalf("the fold of %s notified %v, want exactly %v: %s is closed and %s is another team's root",
			f.child, got, want, f.closedGrand, f.outsider)
	}
	source := f.rig.lastSeqOf(t, f.child)
	got := notices[0]
	if got.by != f.child || got.cause != contracts.DispatchStopCauseCancelled || got.bySeq != source {
		t.Fatalf("the notification on %s = by %q, cause %q, by_seq %d; want %s, %s, %d",
			got.issue, got.by, got.cause, got.bySeq, f.child, contracts.DispatchStopCauseCancelled, source)
	}
	if got.seq == got.bySeq {
		t.Fatalf("the notification on %s carries by_seq %d, also its own sequence: this case cannot tell the two apart", got.issue, got.bySeq)
	}
}

// TestARefusedFoldNotifiesNobody is the acceptance counterpart turned around: the same fold sent
// by a caller the fold refuses writes no cancellation, so it must notify nobody. A producer that
// fanned out before its write's authorization would fail here.
func TestARefusedFoldNotifiesNobody(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	stranger := f.rig.provenSession(t, "ses-not-the-parents-architect")
	requireChildStatusRefusal(t, stranger.send(t, http.MethodPatch, "/api/v2/issues/"+f.child, f.fold), "STATUS_WRITE_NOT_PERMITTED", "")
	if notices := stopNotices(t, f.rig); len(notices) != 0 {
		t.Fatalf("a refused fold notified %+v, want nobody", notices)
	}
	// And the same rig does notify on the permitted fold, so the silence above is the refusal's.
	f.foldChild(t)
	if notices := stopNotices(t, f.rig); len(notices) == 0 {
		t.Fatal("the permitted fold in the same rig notified nobody: the case above proves nothing")
	}
}

// TestARepeatedFoldDoesNotFanOutAgain is REPLAY at the producer: the exact retry of a fold
// returns the already closed issue (issue_patch.go's retry path) and must write no second
// notification. The receiver's fence is the second line against a replay; this is the first.
func TestARepeatedFoldDoesNotFanOutAgain(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	f.foldChild(t)
	first := stopNotices(t, f.rig)
	if len(first) != 1 {
		t.Fatalf("premise: the fold notified %+v, want one notification", first)
	}
	f.foldChild(t)
	if again := stopNotices(t, f.rig); len(again) != len(first) {
		t.Fatalf("the repeated fold left %d notifications, want the first fold's %d alone: %+v", len(again), len(first), again)
	}
}

// TestAnOrdinaryCloseIsNotACancellation pins the predicate's other side: a close that records any
// disposition but cancelled stops nothing and notifies nobody. It closes an issue with no merged
// pull request and no Verification document, which is what lets a person's plain close through —
// the fold rig's child has a merged pull request whose checks do not pass, and a person's close of
// it answered 409 ISSUE_CHECKS_NOT_PASSING.
func TestAnOrdinaryCloseIsNotACancellation(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	plain := f.rig.issue(t, []string{"legion"}, "", "in_progress")
	beneath := f.rig.issueIn(t, legionOtherProject, plain, "in_progress", "legion")
	if closed := f.rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+plain, map[string]any{"status": "done"}); closed.Code != http.StatusOK {
		t.Fatalf("a person's ordinary close of %s: status=%d body=%s", plain, closed.Code, closed.Body.String())
	}
	payload := newestEventPayload[map[string]any](t, f.rig.database, "issue.closed", plain)
	if mark, ok := payload["close"].(map[string]any); !ok || mark["disposition"] == "cancelled" {
		t.Fatalf("premise: the person's close of %s recorded close %v, want a disposition other than cancelled", plain, payload["close"])
	}
	// The premise that makes this a discriminating negative: an open cross-project recipient
	// exists at the moment of the close. Without one, a predicate that fanned out on EVERY
	// issue.closed would also notify nobody, and this case would prove nothing.
	if open := f.rig.issueStatus(t, beneath); open == "done" || open == "icebox" {
		t.Fatalf("premise: %s stands %s at the close, want it open so a wrong predicate has someone to notify", beneath, open)
	}
	if notices := stopNotices(t, f.rig); len(notices) != 0 {
		t.Fatalf("an ordinary close notified %+v, want nobody", notices)
	}
}

func (rig *legionStatusRig) issueStatus(t *testing.T, key string) string {
	t.Helper()
	var status string
	if err := rig.database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, key).Scan(&status); err != nil {
		t.Fatalf("read the status of %s: %v", key, err)
	}
	return status
}

func (f foldRig) reasonedClose(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return f.owner.send(t, http.MethodPost, "/api/v2/issues/"+f.child+"/close", map[string]any{
		"request_id": uuid.NewString(), "expected_revision": issueLastSeq(t, f.rig.database, f.child),
		"reason": "The parent cancels the unfinished checks; the work is no longer wanted.",
	})
}

// TestAReasonedCancelledCloseHasNoReachableRecipient is the OTHER authoritative cancelled-close
// writer, driven through the close route — no test did that before. It records, as measurements,
// the two reasons its fan-out is empty on this base, and keeps them apart because only one of them
// is a deliberate product rule:
//
//  1. PRODUCT RULE. The route refuses a reasoned cancellation while any child is open, 409
//     CLOSE_CHILD_OPEN — the route's own documentation says it "permits cancellation when
//     verification finds unfinished work and no child is open".
//  2. THIS WALK'S DESIGN. Once every child is closed, the only open descendants left hang beneath a
//     closed child, and the walk does not pass a closed issue.
//
// The positive half: the same route DOES record a cancellation once its children are closed, so
// the emptiness is about recipients, not about the writer failing to cancel.
func TestAReasonedCancelledCloseHasNoReachableRecipient(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	refused := f.reasonedClose(t)
	if refused.Code == http.StatusOK || !strings.Contains(refused.Body.String(), "CLOSE_CHILD_OPEN") {
		t.Fatalf("reason 1: the reasoned close of %s with %s open beneath it answered %d %s; want 409 CLOSE_CHILD_OPEN",
			f.child, f.grandchild, refused.Code, refused.Body.String())
	}
	if notices := stopNotices(t, f.rig); len(notices) != 0 {
		t.Fatalf("a refused reasoned close notified %+v, want nobody", notices)
	}
	t.Logf("MEASURED reason 1: the reasoned close of %s with an open child answered %d %s", f.child, refused.Code, refused.Body.String())

	// Close the open child, and leave an open issue beneath a closed one instead.
	closedChild := f.rig.issueIn(t, legionOtherProject, f.child, "in_progress", "legion")
	openUnderClosed := f.rig.issueIn(t, legionOtherProject, closedChild, "in_progress", "legion")
	for _, key := range []string{f.grandchild, closedChild} {
		if closed := f.rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}); closed.Code != http.StatusOK {
			t.Fatalf("premise: a person closes %s: status=%d body=%s", key, closed.Code, closed.Body.String())
		}
	}
	cancelled := f.reasonedClose(t)
	if cancelled.Code != http.StatusOK {
		t.Fatalf("with every child closed, the reasoned close of %s answered %d %s; want 200", f.child, cancelled.Code, cancelled.Body.String())
	}
	payload := newestEventPayload[map[string]any](t, f.rig.database, "issue.closed", f.child)
	if mark, ok := payload["close"].(map[string]any); !ok || mark["disposition"] != "cancelled" {
		t.Fatalf("premise: the reasoned close of %s recorded close %v, want disposition cancelled", f.child, payload["close"])
	}
	reached := reachedBy(stopNotices(t, f.rig))
	t.Logf("MEASURED reason 2: the reasoned cancellation of %s, with %s closed and %s open beneath it, notified %v",
		f.child, closedChild, openUnderClosed, reached)
	if slices.Contains(reached, openUnderClosed) {
		t.Fatalf("the walk reached %s through the closed %s: reason 2 no longer holds", openUnderClosed, closedChild)
	}
}

// TestAVerifiedCloseIsNotACancellation is the verified-close negative. A verified close of an issue
// with an open cross-project descendant would be the discriminating case, but a verified close
// refuses while a child is open — so this case reads what actually happens and says which.
func TestAVerifiedCloseIsNotACancellation(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VCLX")
	rig.protectedMerge(t, 70)
	child := issueInRepository(t, rig.handler, "VCLY", closeRepo, "A cross-project child of the verified issue")
	if moved := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+child.Key,
		map[string]any{"parent": rig.issue, "status": "in_progress"}, "alice"); moved.Code != http.StatusOK {
		t.Fatalf("put %s under %s: status=%d body=%s", child.Key, rig.issue, moved.Code, moved.Body.String())
	}
	answer := rig.close(t, tourPerson("alice"), uuid.NewString(), rig.revision(t))
	var count int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events where type = $1`, contracts.DispatchIssueStopped).Scan(&count); err != nil {
		t.Fatalf("count the stop notifications: %v", err)
	}
	if answer.Code != http.StatusOK {
		t.Logf("the verified close of %s with %s open beneath it answered %d %s: a verified close cannot carry an open "+
			"descendant, so this negative has no recipient to discriminate on", rig.issue, child.Key, answer.Code, answer.Body.String())
		if count != 0 {
			t.Fatalf("a REFUSED verified close notified %d issues, want none", count)
		}
		return
	}
	if mark := rig.closedMark(t); mark == nil || mark.Disposition == model.IssueCloseCancelled {
		t.Fatalf("premise: the verified close recorded %+v, want a disposition other than cancelled", mark)
	}
	if count != 0 {
		t.Fatalf("a verified close with %s open beneath it notified %d issues, want none", child.Key, count)
	}
}

// TestTheWalkDoesNotPassAClosedChildToReachAnOpenGrandchild decides whether an empty cancelled-close
// fan-out is the product's design or the walk's. The tree: the cancelled issue X, its child Y
// already closed, and Y's own child Z still open in another project. Without the parent-status
// rule that tree can exist. The walk stops at any issue that is not open, so it does not reach Z.
//
// This case MEASURES that and records it either way; it does not decide whether Z ought to be
// reached. That is the owner's question: the route's refusal while a child is open is a deliberate
// product rule, while not passing a closed child is this walk's own design choice.
func TestTheWalkDoesNotPassAClosedChildToReachAnOpenGrandchild(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	closedChild := f.rig.issueIn(t, brokerTestProject, f.child, "in_progress", "legion")
	openUnderClosed := f.rig.issueIn(t, legionOtherProject, closedChild, "in_progress", "legion")
	if closed := f.rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+closedChild, map[string]any{"status": "done"}); closed.Code != http.StatusOK {
		t.Fatalf("premise: a person closes %s while %s is open beneath it: status=%d body=%s — the tree cannot exist here",
			closedChild, openUnderClosed, closed.Code, closed.Body.String())
	}
	if got := f.rig.issueStatus(t, openUnderClosed); got == "done" || got == "icebox" {
		t.Fatalf("premise: %s stands %s, want it open beneath the closed %s", openUnderClosed, got, closedChild)
	}
	// Adding children wrote events on the child, so the sequence the fold read at seed time is
	// stale: the fold must carry the current one, or it is refused 409 ISSUE_CHANGED.
	f.fold["expected_sequence"] = issueLastSeq(t, f.rig.database, f.child)
	f.foldChild(t)
	reached := reachedBy(stopNotices(t, f.rig))
	t.Logf("MEASURED: the fold of %s, with %s closed beneath it and %s open beneath that, notified %v",
		f.child, closedChild, openUnderClosed, reached)
	if slices.Contains(reached, openUnderClosed) {
		t.Fatalf("the walk reached %s through the closed %s: this case's record of the walk no longer holds", openUnderClosed, closedChild)
	}
	// The acceptance beside it, in the same fold: the open grandchild that hangs directly from the
	// cancelled issue IS reached, so the silence about the other is the closed child's, not the rig's.
	if !slices.Contains(reached, f.grandchild) {
		t.Fatalf("the same fold did not reach %s, the open grandchild directly beneath %s: the case above proves nothing", f.grandchild, f.child)
	}
}
