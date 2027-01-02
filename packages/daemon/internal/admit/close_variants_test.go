package admit

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/blockers"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

// The close variants of a held parent's return, each driven through Dispatch's own inputs: the
// listing a controller tick mirrors, and the issue.closed event the blockers mirror and the engine
// take. Dispatch is the only close judge here: no test writes a child's local record closed, and
// the admission rig holds no Dispatch client, so no daemon close read can stand in for an event.

const (
	cvParent = "LEGION-340"
	cvChild  = "LEGION-341"
	cvFiller = "LEGION-349"
)

func cvClosed(key, parent string, seq int64) intake.DispatchIssue {
	return intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.closed", Status: record.DoneStatus,
		Title: key, Parent: parent, Rank: key}
}

func cvListing(t *testing.T, pool *pgxpool.Pool, admission *Admission, id string, observed ...intake.IssueStatus) {
	t.Helper()
	mirror := blockers.NewMirror(record.NewStore(), testProject)
	if _, err := applyRankedFact(t, context.Background(), pool, "controller", id, intake.ControllerTick{Observed: observed}, mirror, admission); err != nil {
		t.Fatalf("apply the listing %s: %v", id, err)
	}
}

func cvMirrorRow(t *testing.T, pool *pgxpool.Pool, key string) record.DispatchIssueRow {
	t.Helper()
	var rows []record.DispatchIssueRow
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if rows, err = record.NewStore().DispatchIssuesOf(context.Background(), tx, []string{key}); err != nil {
			t.Fatalf("read the mirror row of %s: %v", key, err)
		}
	})
	if len(rows) != 1 {
		t.Fatalf("the mirror holds %d rows for %s, want one: %+v", len(rows), key, rows)
	}
	return rows[0]
}

// cvHeldParent seeds a root parent that waits in awaiting_children on held's start, with one child
// that the mirror shows open, and checks that a pass keeps the hold while the child is open.
func cvHeldParent(t *testing.T, pool *pgxpool.Pool, admission *Admission, held phase.Phase, pr record.PullRequestState) (task string, waited time.Time) {
	t.Helper()
	seedStarted(t, pool, cvFiller, phase.Implementing, nil)
	task = "Continue " + cvParent + ". Issue: " + cvParent + ". Phase: " + string(held) + ". Handoff commit: head. Pull request: acme/widgets#42."
	waited = spWaiting(t, pool, cvParent, held, task, "the start of "+string(held)+" waited while "+cvChild+" (in_progress) was open", nil)
	seedPullRequest(t, pool, cvParent, 42, pr)
	seedMirrorChild(t, pool, cvChild, "in_progress", cvParent)

	spPass(t, pool, admission)

	if got := issue(t, pool, cvParent); got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil || got.ChildrenWait.Start != held {
		t.Fatalf("the parent while %s is open = phase %s, held start %+v; want awaiting_children holding %s", cvChild, got.Phase, got.ChildrenWait, held)
	}
	if got := startsOf(t, pool, cvParent); len(got) != 0 {
		t.Fatalf("the parent's starts while %s is open = %+v, want none", cvChild, got)
	}
	return task, waited
}

func cvAssertReturned(t *testing.T, pool *pgxpool.Pool, to phase.Phase, task string, waited time.Time) []midPhaseStart {
	t.Helper()
	got := issue(t, pool, cvParent)
	if got.Phase != to || got.ChildrenWait != nil || got.Status != workflow.PhaseStatus(to) ||
		got.ChildrenWaitedAt == nil || !got.ChildrenWaitedAt.Equal(waited) {
		t.Fatalf("the parent after its child's close = phase %s, held start %+v, status %s, waited at %v; want %s with no held start, status %s and the wait's moment %v kept",
			got.Phase, got.ChildrenWait, got.Status, got.ChildrenWaitedAt, to, workflow.PhaseStatus(to), waited)
	}
	role := recordtest.LineRole(to)
	starts := startsOf(t, pool, cvParent)
	if len(starts) != 1 || starts[0].role != role || !starts[0].needsSlot || starts[0].task == "" {
		t.Fatalf("the parent's starts after its child's close = %+v, want one %s start with a task, waiting for a slot", starts, role)
	}
	if task != "" && starts[0].task != task {
		t.Fatalf("the %s's task after the return = %q, want the held task %q", role, starts[0].task, task)
	}
	return starts
}

// Variant (a): Dispatch's issue.closed of the last open child returns a same-project parent held
// in implementing, held in reviewing after its pull request merged, and a parent below the root.
func TestCloseVariantAnIssueClosedReturnsEachHeldPhase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		held, to phase.Phase
		pr       record.PullRequestState
		heldTask bool
	}{
		{name: "implementing", held: phase.Implementing, to: phase.Implementing, pr: record.PullRequestOpen, heldTask: true},
		{name: "merged reviewing", held: phase.Reviewing, to: phase.Reviewing, pr: record.PullRequestMerged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 1)
			task, waited := cvHeldParent(t, pool, admission, tc.held, tc.pr)

			applyMirrored(t, pool, admission, "child-closed", cvClosed(cvChild, cvParent, 2), admission.engine)
			spPass(t, pool, admission)

			if !tc.heldTask {
				task = ""
			}
			cvAssertReturned(t, pool, tc.to, task, waited)
		})
	}

	t.Run("nested parent", func(t *testing.T) {
		const (
			root       = "LEGION-380"
			nested     = "LEGION-381"
			grandchild = "LEGION-382"
		)
		pool := migratedPool(t)
		admission := quiet(t, 3)
		spSeedParent(t, pool, root, phase.Implementing, true, nil)
		putIssue(t, pool, record.Issue{Key: nested, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: testProject, Title: nested, Tree: root, Parent: record.ParentOf(root), Phase: phase.Implementing,
			Generation: 1, Status: "in_progress", Rank: nested})
		for _, key := range []string{root, nested} {
			seedStandingEntry(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: "implementer"}, 1,
				"Continue "+key+". Issue: "+key+". Phase: implementing.", fixedNow.Add(-time.Hour))
		}
		seedMirrorChild(t, pool, nested, "in_progress", root)
		seedMirrorChild(t, pool, grandchild, "todo", nested)

		spPass(t, pool, admission)
		held := issue(t, pool, nested)
		if held.Phase != phase.AwaitingChildren || held.ChildrenWait == nil || held.ChildrenWait.Start != phase.Implementing || held.ChildrenWait.Task == "" {
			t.Fatalf("%s while %s is open = phase %s, held start %+v; want awaiting_children holding implementing with its task", nested, grandchild, held.Phase, held.ChildrenWait)
		}

		applyMirrored(t, pool, admission, "grandchild-closed", cvClosed(grandchild, nested, 2), admission.engine)
		spPass(t, pool, admission)

		got := issue(t, pool, nested)
		if got.Phase != phase.Implementing || got.ChildrenWait != nil || got.Status != "in_progress" {
			t.Fatalf("%s after Dispatch closed %s = phase %s, held start %+v, status %s; want implementing, no held start, in_progress",
				nested, grandchild, got.Phase, got.ChildrenWait, got.Status)
		}
		if starts := startsOf(t, pool, nested); len(starts) != 1 || starts[0].role != claim.RoleImplementer || starts[0].task != held.ChildrenWait.Task {
			t.Fatalf("%s's starts after its return = %+v, want one implementer start on the held task %q", nested, starts, held.ChildrenWait.Task)
		}
		if got := issue(t, pool, root).Phase; got != phase.AwaitingChildren {
			t.Fatalf("%s while %s works after its return = %s, want awaiting_children still", root, nested, got)
		}
	})
}

// Variant (b): the listing returns the parent, a newer listing of the child reopened re-holds it,
// and then Dispatch's older issue.closed arrives. The older close does not undo the re-hold.
func TestCloseVariantAnOlderIssueClosedDoesNotUndoTheReHold(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	task, waited := cvHeldParent(t, pool, admission, phase.Implementing, record.PullRequestOpen)

	cvListing(t, pool, admission, "listing-done", intake.IssueStatus{Key: cvChild, Project: testProject, Status: record.DoneStatus, Seq: 2, Parent: cvParent})
	spPass(t, pool, admission)
	cvAssertReturned(t, pool, phase.Implementing, task, waited)

	cvListing(t, pool, admission, "listing-reopened", intake.IssueStatus{Key: cvChild, Project: testProject, Status: "in_progress", Seq: 4, Parent: cvParent})
	spPass(t, pool, admission)
	if got := issue(t, pool, cvParent); got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil || got.ChildrenWait.Start != phase.Implementing {
		t.Fatalf("the parent after the listing showed %s reopened = phase %s, held start %+v; want awaiting_children holding implementing again",
			cvChild, got.Phase, got.ChildrenWait)
	}
	reheld, reheldStarts := issue(t, pool, cvParent), startsOf(t, pool, cvParent)

	applyMirrored(t, pool, admission, "child-closed-older", cvClosed(cvChild, cvParent, 3), admission.engine)
	spPass(t, pool, admission)

	if row := cvMirrorRow(t, pool, cvChild); row.Status != "in_progress" {
		t.Fatalf("the mirror row of %s after the older close = %+v, want in_progress from the newer listing at 4", cvChild, row)
	}
	if got := issue(t, pool, cvParent); got.Phase != phase.AwaitingChildren || !reflect.DeepEqual(got.ChildrenWait, reheld.ChildrenWait) {
		t.Fatalf("the parent after the older close = phase %s, held start %+v; want awaiting_children with the re-hold %+v kept",
			got.Phase, got.ChildrenWait, reheld.ChildrenWait)
	}
	if got := startsOf(t, pool, cvParent); !reflect.DeepEqual(got, reheldStarts) {
		t.Fatalf("the parent's starts after the older close = %+v, want the re-hold's %+v", got, reheldStarts)
	}
}

// Variant (c), first half: a return made before a daemon restart holds across it. The restarted
// admission's boot pass moves the parent nowhere and starts nothing again.
func TestCloseVariantTheReturnHoldsAcrossARestart(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	task, waited := cvHeldParent(t, pool, admission, phase.Implementing, record.PullRequestOpen)
	applyMirrored(t, pool, admission, "child-closed", cvClosed(cvChild, cvParent, 2), admission.engine)
	spPass(t, pool, admission)
	starts := cvAssertReturned(t, pool, phase.Implementing, task, waited)

	restarted := quiet(t, 1)
	applyUnsettled(t, pool, "boot", "boot:LEGION:2", intake.DaemonBooted{Boot: 2}, engineStub{}, restarted)
	drainRank(t, pool, restarted)
	spPass(t, pool, restarted)

	if again := cvAssertReturned(t, pool, phase.Implementing, task, waited); !reflect.DeepEqual(again, starts) {
		t.Fatalf("the parent's starts after the restart = %+v, want the return's %+v", again, starts)
	}
}

// Variant (c), second half: the daemon stops after Dispatch's issue.closed is applied and before
// the pass it owes. The next boot's pass makes the unfinished return.
func TestCloseVariantTheBootRetriesAnUnfinishedReturn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	stopped := quiet(t, 1)
	task, waited := cvHeldParent(t, pool, stopped, phase.Implementing, record.PullRequestOpen)

	applyUnsettled(t, pool, "dispatch", "child-closed", cvClosed(cvChild, cvParent, 2),
		blockers.NewMirror(record.NewStore(), testProject), stopped.engine, stopped)
	if owed, paid := owedCounts(stopped); owed <= paid {
		t.Fatalf("the close left the owed count %d and the count paid %d, want a pass owed and unpaid", owed, paid)
	}
	if got := issue(t, pool, cvParent); got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil {
		t.Fatalf("the parent before any pass after the close = phase %s, held start %+v; want awaiting_children still: the return is unfinished",
			got.Phase, got.ChildrenWait)
	}
	if row := cvMirrorRow(t, pool, cvChild); row.Status != record.DoneStatus || row.Seq != 2 {
		t.Fatalf("the mirror row of %s after the close = %+v, want done at 2", cvChild, row)
	}

	booted := quiet(t, 1)
	applyUnsettled(t, pool, "boot", "boot:LEGION:2", intake.DaemonBooted{Boot: 2}, engineStub{}, booted)
	drainRank(t, pool, booted)

	cvAssertReturned(t, pool, phase.Implementing, task, waited)
}

// Variant (d): the grandchild's issue.closed returns the parent, and the parent's own issue.closed
// returns the grandparent. Neither close is written to a local record or read by the daemon.
func TestCloseVariantAGrandparentComesBackFromDispatchEventsAlone(t *testing.T) {
	t.Parallel()
	const (
		grandparent = "LEGION-390"
		parent      = "LEGION-391"
		grandchild  = "LEGION-392"
	)
	pool := migratedPool(t)
	admission := quiet(t, 3)
	spSeedParent(t, pool, grandparent, phase.Implementing, true, nil)
	putIssue(t, pool, record.Issue{Key: parent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: parent, Tree: grandparent, Parent: record.ParentOf(grandparent), Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: parent})
	for _, key := range []string{grandparent, parent} {
		seedStandingEntry(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: "implementer"}, 1,
			"Continue "+key+". Issue: "+key+". Phase: implementing.", fixedNow.Add(-time.Hour))
	}
	seedMirrorChild(t, pool, parent, "in_progress", grandparent)
	seedMirrorChild(t, pool, grandchild, "todo", parent)

	spPass(t, pool, admission)
	for _, key := range []string{grandparent, parent} {
		if got := issue(t, pool, key).Phase; got != phase.AwaitingChildren {
			t.Fatalf("%s while %s is open = %s, want awaiting_children", key, grandchild, got)
		}
	}

	applyMirrored(t, pool, admission, "grandchild-closed", cvClosed(grandchild, parent, 2), admission.engine)
	spPass(t, pool, admission)
	if got := issue(t, pool, parent).Phase; got != phase.Implementing {
		t.Fatalf("%s once Dispatch closed %s = %s, want implementing", parent, grandchild, got)
	}
	if got := issue(t, pool, grandparent).Phase; got != phase.AwaitingChildren {
		t.Fatalf("%s while %s works after its return = %s, want awaiting_children still", grandparent, parent, got)
	}

	closeParent := cvClosed(parent, grandparent, 2)
	closeParent.PersonActor = "a-person"
	applyMirrored(t, pool, admission, "parent-closed", closeParent, admission.engine)
	spPass(t, pool, admission)

	if got := issue(t, pool, grandparent); got.Phase != phase.Implementing || got.ChildrenWait != nil {
		t.Fatalf("%s once Dispatch closed %s = phase %s, held start %+v; want implementing with no held start", grandparent, parent, got.Phase, got.ChildrenWait)
	}
}
