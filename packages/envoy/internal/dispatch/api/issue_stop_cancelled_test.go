package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
	f.parent = newFoldParentAtTesting(t, rig, childStatusArchitect)
	f.child = rig.issue(t, nil, f.parent, "testing")
	f.carrier = rig.issue(t, nil, "", "in_progress")
	f.grandchild = rig.issueIn(t, legionOtherProject, f.child, "in_progress", "legion")
	f.closedGrand = rig.issueIn(t, legionOtherProject, f.child, "done")
	f.outsider = rig.issueIn(t, legionOtherProject, "", "in_progress", "legion")
	proof := verifiedCloseRig{routeTour: &routeTour{handler: rig.handler, database: rig.database, served: rig.served}, issue: f.child}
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
	// The tree the pass-through walk reaches into: a closed child with an open issue beneath it.
	// A pass-through that leaked into non-cancellations would notify the issue beneath it here.
	closedChild := f.rig.issueIn(t, legionOtherProject, plain, "in_progress", "legion")
	underClosed := f.rig.issueIn(t, legionOtherProject, closedChild, "in_progress", "legion")
	f.rig.moveAsPerson(t, closedChild, "done")
	if closed := f.rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+plain, map[string]any{"status": "done"}); closed.Code != http.StatusOK {
		t.Fatalf("a person's ordinary close of %s: status=%d body=%s", plain, closed.Code, closed.Body.String())
	}
	payload := newestEventPayload[map[string]any](t, f.rig.database, "issue.closed", plain)
	if mark, ok := payload["close"].(map[string]any); !ok || mark["disposition"] == "cancelled" {
		t.Fatalf("premise: the person's close of %s recorded close %v, want a disposition other than cancelled", plain, payload["close"])
	}
	// The premise that makes this a discriminating negative: open cross-project recipients exist
	// at the moment of the close, one directly beneath and one beneath a closed child. Without
	// them, a predicate that fanned out on EVERY issue.closed would also notify nobody.
	for _, key := range []string{beneath, underClosed} {
		if open := f.rig.issueStatus(t, key); open == "done" {
			t.Fatalf("premise: %s stands %s at the close, want it open so a wrong predicate has someone to notify", key, open)
		}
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

// TestARefusedReasonedCloseNotifiesNobody is the owner's accepted empty case: no write, because the
// close was refused. The route refuses a reasoned cancellation while any child is open, 409
// CLOSE_CHILD_OPEN — its own documentation says it "permits cancellation when verification finds
// unfinished work and no child is open".
func TestARefusedReasonedCloseNotifiesNobody(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	wantCloseRefused(t, f.reasonedClose(t), apicode.CloseChildOpen, f.grandchild)
	if status := f.rig.issueStatus(t, f.child); status == "done" {
		t.Fatalf("the refused close left %s done, want it open with %s beneath it", f.child, f.grandchild)
	}
	if notices := stopNotices(t, f.rig); len(notices) != 0 {
		t.Fatalf("a refused reasoned close notified %+v, want nobody", notices)
	}
}

// TestAReasonedCancelledCloseReachesTheOpenGrandchildBeneathAClosedChild is the owner's required
// case, through the close route: a successful reasoned cancellation, its child Y closed, and Y's
// child Z open in another project. Z receives the stop; the closed Y is passed through and is not
// notified itself.
func TestAReasonedCancelledCloseReachesTheOpenGrandchildBeneathAClosedChild(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	closedChild := f.rig.issueIn(t, legionOtherProject, f.child, "in_progress", "legion")
	openUnderClosed := f.rig.issueIn(t, legionOtherProject, closedChild, "in_progress", "legion")
	// Every direct child closed, or the route refuses the cancellation (the case above).
	for _, key := range []string{f.grandchild, closedChild} {
		f.rig.moveAsPerson(t, key, "done")
	}
	cancelled := f.reasonedClose(t)
	record := wantClosed(t, cancelled, closeOutcomeClosed)
	payload := newestEventPayload[map[string]any](t, f.rig.database, "issue.closed", f.child)
	if mark, ok := payload["close"].(map[string]any); !ok || mark["disposition"] != "cancelled" {
		t.Fatalf("premise: the reasoned close of %s recorded close %v, want disposition cancelled", f.child, payload["close"])
	}
	notices := stopNotices(t, f.rig)
	if got, want := reachedBy(notices), []string{openUnderClosed}; !slices.Equal(got, want) {
		t.Fatalf("the reasoned cancellation of %s notified %v, want exactly %v: %s beneath the closed %s, and not the closed %s itself",
			f.child, got, want, openUnderClosed, closedChild, closedChild)
	}
	source := f.rig.lastSeqOf(t, f.child)
	if got := notices[0]; got.by != f.child || got.cause != contracts.DispatchStopCauseCancelled || got.bySeq != source || got.seq == got.bySeq {
		t.Fatalf("the notification on %s = by %q, cause %q, by_seq %d at its own sequence %d; want %s, %s, %d, and two different sequences",
			got.issue, got.by, got.cause, got.bySeq, got.seq, f.child, contracts.DispatchStopCauseCancelled, source)
	}
	replay := f.owner.send(t, http.MethodPost, "/api/v2/issues/"+f.child+"/close", map[string]any{
		"request_id": record.RequestID, "expected_revision": record.ExpectedRevision, "reason": record.Reason,
	})
	if replay.Code != http.StatusOK || !sameCloseRecord(replay, cancelled) {
		t.Fatalf("the repeated reasoned close answered %d %s, want the first answer %s", replay.Code, replay.Body.String(), cancelled.Body.String())
	}
	f.requireCancelledNotices(t, "the repeated reasoned cancellation", []string{openUnderClosed})
}

// TestAVerifiedCloseIsNotACancellation is the verified-close negative, on the tree the pass-through
// reaches into: the verified issue's child closed and an open issue beneath that child in another
// project. A verified close refuses while a direct child is open, so the child is closed first; the
// open issue beneath it is the recipient a leaking pass-through would notify.
func TestAVerifiedCloseIsNotACancellation(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VCLX")
	rig.protectedMerge(t, 70)
	child := issueInRepository(t, rig.handler, "VCLY", closeRepo, "A cross-project child of the verified issue")
	grandchild := issueInRepository(t, rig.handler, "VCLZ", closeRepo, "An open issue beneath the closed child")
	for _, edge := range []struct{ key, parent, status string }{
		{child.Key, rig.issue, "in_progress"}, {grandchild.Key, child.Key, "in_progress"}, {child.Key, "", "done"},
	} {
		body := map[string]any{"status": edge.status}
		if edge.parent != "" {
			body["parent"] = edge.parent
		}
		if moved := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+edge.key, body, "alice"); moved.Code != http.StatusOK {
			t.Fatalf("premise: move %s to %v: status=%d body=%s", edge.key, body, moved.Code, moved.Body.String())
		}
	}
	answer := rig.close(t, tourPerson("alice"), uuid.NewString(), rig.revision(t))
	var count int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events where type = $1`, contracts.DispatchIssueStopped).Scan(&count); err != nil {
		t.Fatalf("count the stop notifications: %v", err)
	}
	if answer.Code != http.StatusOK {
		t.Fatalf("the verified close of %s, its child %s closed and %s open beneath it, answered %d %s; want 200 so the negative has a recipient",
			rig.issue, child.Key, grandchild.Key, answer.Code, answer.Body.String())
	}
	if mark := rig.closedMark(t); mark == nil || mark.Disposition == model.IssueCloseCancelled {
		t.Fatalf("premise: the verified close recorded %+v, want a disposition other than cancelled", mark)
	}
	if count != 0 {
		t.Fatalf("a verified close with %s open beneath its closed child notified %d issues, want none", grandchild.Key, count)
	}
}

// TestAFoldReachesTheOpenGrandchildBeneathAClosedChild is the fold counterpart of the reasoned
// case: the folded child's own child closed, and an open issue beneath that in another project. It
// is reached, and so is the open grandchild directly beneath the folded child.
func TestAFoldReachesTheOpenGrandchildBeneathAClosedChild(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	closedChild := f.rig.issueIn(t, brokerTestProject, f.child, "in_progress", "legion")
	openUnderClosed := f.rig.issueIn(t, legionOtherProject, closedChild, "in_progress", "legion")
	f.rig.moveAsPerson(t, closedChild, "done")
	if got := f.rig.issueStatus(t, openUnderClosed); got == "done" {
		t.Fatalf("premise: %s stands %s, want it open beneath the closed %s", openUnderClosed, got, closedChild)
	}
	// Adding children wrote events on the child, so the sequence the fold read at seed time is
	// stale: the fold must carry the current one, or it is refused 409 ISSUE_CHANGED.
	f.fold["expected_sequence"] = issueLastSeq(t, f.rig.database, f.child)
	f.foldChild(t)
	want := []string{f.grandchild, openUnderClosed}
	slices.Sort(want)
	if got := reachedBy(stopNotices(t, f.rig)); !slices.Equal(got, want) {
		t.Fatalf("the fold of %s notified %v, want exactly %v: %s beneath the closed %s, %s directly beneath, and not the closed %s itself",
			f.child, got, want, openUnderClosed, closedChild, f.grandchild, closedChild)
	}
}

// TestTheWalkPassesAClosedIntermediateInEveryProject is the Dispatch twin of
// TestTheLocalStopPassesAClosedIntermediate (daemon/internal/workflow): the same shape, root X
// stopped, a closed child, an open issue beneath it. The two halves live in two Go modules, so they
// are two test files. Every open row beneath a closed child gets a notice, whatever its project:
//   - beneath a closed child of X's own project, an open issue of X's project, which X's own daemon
//     also reaches through the closed child (the local twin measures that walk);
//   - beneath the same closed child, an open issue of another project;
//   - beneath a closed child of ANOTHER project, an open issue of that project.
//
// The closed children are passed through and not notified.
func TestTheWalkPassesAClosedIntermediateInEveryProject(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	seedProject(t, rig.brokerTokenRig, legionOtherProject, "Other")
	root := rig.issueIn(t, brokerTestProject, "", "in_progress", "legion")
	closedLocal := rig.issueIn(t, brokerTestProject, root, "in_progress", "legion")
	localUnder := rig.issueIn(t, brokerTestProject, closedLocal, "in_progress", "legion")
	foreignUnder := rig.issueIn(t, legionOtherProject, closedLocal, "in_progress", "legion")
	closedForeign := rig.issueIn(t, legionOtherProject, root, "in_progress", "legion")
	foreignUnderForeign := rig.issueIn(t, legionOtherProject, closedForeign, "in_progress", "legion")
	for _, key := range []string{closedLocal, closedForeign} {
		rig.moveAsPerson(t, key, "done")
	}
	rig.moveAsPerson(t, root, "backlog")
	want := []string{localUnder, foreignUnder, foreignUnderForeign}
	slices.Sort(want)
	if got := reachedBy(stopNotices(t, rig)); !slices.Equal(got, want) {
		t.Fatalf("the backlog of %s notified %v, want exactly %v: every open row beneath the closed %s and %s, and not those closed children",
			root, got, want, closedLocal, closedForeign)
	}
}
