package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// A cancelled close is the one stop cause whose own project's daemon walks nothing beneath the
// stopped issue: the daemon ends the cancelled child's own work (leaveCancelledChild) and leaves
// its open descendants' records in the workflow. So for cause=cancelled the fan-out counts no project as
// covered, and every open descendant of the cancelled child, its own project's included, gets a
// stop notification of its own. A backlog and a label removal keep the stopped issue's project
// covered: that project's daemon walks the tree beneath the stopped issue itself
// (TestTheCrossProjectWalkReachesWhatTheLocalStopReaches is the control for those causes).

// sameProjectTree is the cancelled child's descendants in its own project, beside the fold rig's
// two cross-project ones:
//
//	child (cancelled)
//	├── open                 notified
//	│   └── underOpen        not notified: open's own daemon walk reaches it
//	└── closed (done)        passed through, not notified
//	    └── underClosed      notified
type sameProjectTree struct {
	open, underOpen, closed, underClosed string
}

func (f foldRig) seedSameProjectTree(t *testing.T) sameProjectTree {
	t.Helper()
	var tree sameProjectTree
	tree.open = f.rig.issueIn(t, brokerTestProject, f.child, "in_progress", "legion")
	tree.underOpen = f.rig.issueIn(t, brokerTestProject, tree.open, "in_progress", "legion")
	tree.closed = f.rig.issueIn(t, brokerTestProject, f.child, "in_progress", "legion")
	tree.underClosed = f.rig.issueIn(t, brokerTestProject, tree.closed, "in_progress", "legion")
	f.rig.moveAsPerson(t, tree.closed, "done")
	for _, key := range []string{tree.open, tree.underOpen, tree.underClosed} {
		if got := f.rig.issueStatus(t, key); got == "done" || got == "icebox" {
			t.Fatalf("premise: %s stands %s, want it open", key, got)
		}
	}
	// Adding children wrote events on the child, so the sequence the fold read at seed time is
	// stale: the fold must carry the current one, or it is refused 409 ISSUE_CHANGED.
	f.fold["expected_sequence"] = issueLastSeq(t, f.rig.database, f.child)
	return tree
}

// requireCancelledNotices checks that every notice names the cancelled child, the cancelled cause
// and the child's own sequence, and that the recipients are exactly want.
func (f foldRig) requireCancelledNotices(t *testing.T, what string, want []string) {
	t.Helper()
	slices.Sort(want)
	notices := stopNotices(t, f.rig)
	if got := reachedBy(notices); !slices.Equal(got, want) {
		t.Fatalf("%s of %s notified %v, want exactly %v", what, f.child, got, want)
	}
	source := f.rig.lastSeqOf(t, f.child)
	for _, got := range notices {
		if got.by != f.child || got.cause != contracts.DispatchStopCauseCancelled || got.bySeq != source || got.seq == got.bySeq {
			t.Fatalf("the notification on %s = by %q, cause %q, by_seq %d at its own sequence %d; want %s, %s, %d, and two different sequences",
				got.issue, got.by, got.cause, got.bySeq, got.seq, f.child, contracts.DispatchStopCauseCancelled, source)
		}
	}
}

// TestAFoldNotifiesEveryOpenDescendantOfItsOwnProject is the fold half of 8b. Beside the
// cross-project grandchild, the folded child's own project holds an open child, an open issue
// beneath it, a closed child and an open issue beneath that. Notified: the open child and the open
// issue beneath the closed child. Not notified: the closed child (passed through), the issue beneath
// the open child (the open child's daemon walks to it), the closed cross-project grandchild, the
// parent, the carrier and the other team's root.
func TestAFoldNotifiesEveryOpenDescendantOfItsOwnProject(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	tree := f.seedSameProjectTree(t)
	f.foldChild(t)
	f.requireCancelledNotices(t, "the fold", []string{f.grandchild, tree.open, tree.underClosed})
}

// TestAReasonedCancellationNotifiesTheOpenIssueOfItsOwnProjectBeneathAClosedChild is the reasoned
// half of 8b. The close route refuses a reasoned cancellation while a direct child is open, so
// every direct child is closed first; what remains open is beneath a closed child, in the child's
// own project. It is notified, and the closed child above it is not.
func TestAReasonedCancellationNotifiesTheOpenIssueOfItsOwnProjectBeneathAClosedChild(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	closed := f.rig.issueIn(t, brokerTestProject, f.child, "in_progress", "legion")
	underClosed := f.rig.issueIn(t, brokerTestProject, closed, "in_progress", "legion")
	for _, key := range []string{f.grandchild, closed} {
		f.rig.moveAsPerson(t, key, "done")
	}
	if cancelled := f.reasonedClose(t); cancelled.Code != http.StatusOK {
		t.Fatalf("with every child closed, the reasoned close of %s answered %d %s; want 200", f.child, cancelled.Code, cancelled.Body.String())
	}
	payload := newestEventPayload[map[string]any](t, f.rig.database, "issue.closed", f.child)
	if mark, ok := payload["close"].(map[string]any); !ok || mark["disposition"] != "cancelled" {
		t.Fatalf("premise: the reasoned close of %s recorded close %v, want disposition cancelled", f.child, payload["close"])
	}
	f.requireCancelledNotices(t, "the reasoned cancellation", []string{underClosed})
}

// TestARefusedCancellationNotifiesNoIssueOfItsOwnProject turns 8b around: a fold and a reasoned
// close that are refused write no cancellation, so not even the open issues of the child's own
// project are notified. The permitted fold in the same rig then notifies them, so the silence is
// the refusal's and not an instrument that sees nothing.
func TestARefusedCancellationNotifiesNoIssueOfItsOwnProject(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	tree := f.seedSameProjectTree(t)
	stranger := f.rig.provenSession(t, "ses-not-the-parents-architect")
	requireChildStatusRefusal(t, stranger.send(t, http.MethodPatch, "/api/v2/issues/"+f.child, f.fold), "STATUS_WRITE_NOT_PERMITTED", "")
	if refused := f.reasonedClose(t); refused.Code == http.StatusOK || !strings.Contains(refused.Body.String(), "CLOSE_CHILD_OPEN") {
		t.Fatalf("the reasoned close of %s with %s open beneath it answered %d %s; want 409 CLOSE_CHILD_OPEN",
			f.child, tree.open, refused.Code, refused.Body.String())
	}
	if status := f.rig.issueStatus(t, f.child); status == "done" {
		t.Fatalf("premise: the refused cancellations left %s %s, want it still open", f.child, status)
	}
	if notices := stopNotices(t, f.rig); len(notices) != 0 {
		t.Fatalf("refused cancellations notified %+v, want nobody", notices)
	}
	f.foldChild(t)
	f.requireCancelledNotices(t, "the permitted fold", []string{f.grandchild, tree.open, tree.underClosed})
}
