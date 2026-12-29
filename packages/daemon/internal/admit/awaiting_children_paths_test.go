package admit

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

const (
	acHeldTask   = "Continue LEGION-300. Issue: LEGION-300. Phase: implementing."
	acHeldReason = "a review asked for changes, while these Dispatch children of LEGION-300 were open: LEGION-301 (backlog)"
)

func TestTheTickNamesAWaitingParentBlockedByItsOpenChildren(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	spWaiting(t, pool, spParent, phase.Implementing, acHeldTask, acHeldReason, nil)
	seedMirrorChild(t, pool, spChild, "backlog", spParent)
	seedMirrorChild(t, pool, "LEGION-302", "done", spParent)

	var held []record.HeldIssue
	var blocked []record.BlockedIssue
	inTx(t, pool, func(tx pgx.Tx) {
		reading, err := admission.tickRead(context.Background(), tx, func() (*passJudgement, error) {
			return (&operation{Admission: admission}).finalJudgement(context.Background(), tx)
		})
		if err != nil {
			t.Fatalf("read the tick's rows: %v", err)
		}
		held, blocked = reading.held, reading.blocked
	})
	if want := []record.BlockedIssue{{Issue: spParent, BlockedBy: []string{spChild}}}; !reflect.DeepEqual(blocked, want) {
		t.Fatalf("the tick's blocked list = %+v, want %+v: the waiting parent with its one open child", blocked, want)
	}
	want := record.HeldIssue{Issue: spParent, Reason: record.HeldAwaitingChildren, HeldBy: []string{spChild}}
	if !slices.ContainsFunc(held, func(row record.HeldIssue) bool { return reflect.DeepEqual(row, want) }) {
		t.Fatalf("the tick's held list = %+v, want %+v beside it", held, want)
	}
}

func TestTheEntrySweepStartsNoRoleOfAWaitingParent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		at     phase.Phase
		starts int
	}{
		{name: "in implementing, the control", at: phase.Implementing, starts: 1},
		{name: "in awaiting_children", at: phase.AwaitingChildren},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 1)
			spSeedParent(t, pool, spParent, tc.at, true, func(issue *record.Issue) {
				if tc.at == phase.AwaitingChildren {
					waited := fixedNow.Add(-2 * time.Hour)
					issue.ChildrenWait = &record.ChildrenWait{Start: phase.Implementing, Task: acHeldTask, Reason: acHeldReason, Since: waited}
					issue.ChildrenWaitedAt = &waited
				}
			})
			token := putWorkerClaim(t, pool, spParent, spParent, claim.RoleImplementer, 1, supervise.StateIdle)
			markGivenEntry(t, pool, token, seededEntry-1)
			seedStandingEntry(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: token},
				seededEntry, seededEntryTask(spParent), fixedNow.Add(-time.Hour))

			var owes bool
			inTx(t, pool, func(tx pgx.Tx) {
				var err error
				if owes, err = admission.OwesEntryWork(context.Background(), tx); err != nil {
					t.Fatalf("ask whether any role is owed its entry's work: %v", err)
				}
			})
			if owes != (tc.starts > 0) {
				t.Fatalf("OwesEntryWork = %t, want %t", owes, tc.starts > 0)
			}
			applySweep(t, pool, admission, "sweep")

			if starts := convergeStarts(t, pool, spParent); len(starts) != tc.starts {
				t.Fatalf("the start rows of %s in %s = %+v, want %d", spParent, tc.at, starts, tc.starts)
			}
		})
	}
}

func awaitingRun(t *testing.T) (*pgxpool.Pool, *Admission) {
	t.Helper()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	admission.UseStalledTreeNotice(deploymentBound(t, ""))
	registerController(t, pool)
	spWaiting(t, pool, "LEGION-950", phase.Implementing, "Continue LEGION-950. Issue: LEGION-950. Phase: implementing.",
		"a review asked for changes, while these Dispatch children of LEGION-950 were open: LEGION-951", nil)
	seedMirror(t, pool, "LEGION-950", "in_progress")
	seedClaim(t, claimStore(t, pool), "LEGION-950", "LEGION-950", claim.RoleArchitect, supervise.StateIdle)
	return pool, admission
}

func TestTheMeasureReadsAWaitingParentAsAFirstPhaseChildrenWait(t *testing.T) {
	t.Parallel()
	const (
		root  = "LEGION-950"
		child = "LEGION-951"
		other = "OTHER-9"
	)

	t.Run("a child nobody released, the line stopped", func(t *testing.T) {
		pool, admission := awaitingRun(t)
		seedMirrorChild(t, pool, child, "backlog", root)
		for pass, roots := range waitPasses(t, pool, admission, nil, root) {
			if want := []string{root}; !reflect.DeepEqual(roots, want) {
				t.Fatalf("after pass %d the controller was told of %v, want %v: a wait on a child nobody released is the tree's own work", pass+1, roots, want)
			}
		}
	})

	t.Run("a child the daemon released, the line stopped", func(t *testing.T) {
		pool, admission := awaitingRun(t)
		seedQuietChild(t, pool, root, child, "A1", phase.Implementing, "in_progress")
		takeSlot(t, pool, child)
		seedMirrorChild(t, pool, child, "in_progress", root, other)
		seedMirrorIn(t, pool, "OTHER", other, "in_progress")
		seedClaim(t, claimStore(t, pool), root, child, claim.RoleImplementer, supervise.StateIdle)
		for pass, roots := range waitPasses(t, pool, admission, []string{child}, root, child) {
			if roots != nil {
				t.Fatalf("pass %d told the controller of %v, want nothing: %s waits on a child the daemon released, and that child waits on %s",
					pass+1, roots, root, other)
			}
		}
		if got := issue(t, pool, root); got.Phase != phase.AwaitingChildren {
			t.Fatalf("%s after the passes = %s, want it waiting still on its released child", root, got.Phase)
		}
	})
}

func TestARootReadmittedFromTheBacklogHoldsNoStart(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	spWaiting(t, pool, spParent, phase.Implementing, acHeldTask, acHeldReason, func(issue *record.Issue) { issue.LastDispatchSeq = 1 })
	seedMirrorChild(t, pool, spChild, "backlog", spParent)

	apply(t, pool, admission, "moved-to-backlog", intake.DispatchIssue{Key: spParent, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "backlog", Title: spParent, Rank: spParent, HandedOver: true}, engine)
	if onBacklog := issue(t, pool, spParent); onBacklog.Phase != phase.Done || onBacklog.ChildrenWait != nil || onBacklog.LingerUntil == nil {
		t.Fatalf("the root on the backlog = phase %s, held start %+v, linger %v; want done, nothing held, lingering", onBacklog.Phase, onBacklog.ChildrenWait, onBacklog.LingerUntil)
	}

	apply(t, pool, admission, "readmitted", intake.DispatchIssue{Key: spParent, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
		Status: "todo", Title: spParent, Rank: spParent, HandedOver: true}, engine)

	got := issue(t, pool, spParent)
	if got.Generation != 2 || got.Phase != phase.Admitted || got.ChildrenWait != nil {
		t.Fatalf("the re-admitted root = generation %d, phase %s, held start %+v; want generation 2 at admitted holding nothing",
			got.Generation, got.Phase, got.ChildrenWait)
	}
}

func TestARootSetBackToTodoFromTheBacklogWaitsInTheLineAndHoldsItsSlotUntilItsGateOpens(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	seedStarted(t, pool, spFiller, phase.Implementing, nil)
	spWaiting(t, pool, spParent, phase.Implementing, acHeldTask, acHeldReason, func(issue *record.Issue) { issue.LastDispatchSeq = 1 })
	seedMirrorChild(t, pool, spChild, "backlog", spParent)

	apply(t, pool, admission, "moved-to-backlog", intake.DispatchIssue{Key: spParent, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "backlog", Title: spParent, Rank: spParent, HandedOver: true}, engine)
	if onBacklog := issue(t, pool, spParent); onBacklog.Phase != phase.Done || onBacklog.LingerUntil == nil {
		t.Fatalf("the root on the backlog = phase %s, linger %v; want done and lingering", onBacklog.Phase, onBacklog.LingerUntil)
	}

	apply(t, pool, admission, "set-back-to-todo", intake.DispatchIssue{Key: spParent, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
		Status: "todo", Title: spParent, Rank: spParent, HandedOver: true}, engine)
	if got := issue(t, pool, spParent); got.Generation != 2 || got.Phase != phase.Admitted || holdsSlot(t, pool, spParent) {
		t.Fatalf("the root set back to todo = generation %d, phase %s, holding a slot %t (slots %v); want generation 2 at admitted holding none while the cap is full",
			got.Generation, got.Phase, holdsSlot(t, pool, spParent), slots(t, pool))
	}
	assertWaiting(t, pool, []string{spParent})

	finished := issue(t, pool, spFiller)
	finished.Phase, finished.Status = phase.Done, "done"
	putIssue(t, pool, finished)
	spPass(t, pool, admission)
	if !holdsSlot(t, pool, spParent) || holdsSlot(t, pool, spFiller) {
		t.Fatalf("slots after the pass = %v, want the root's alone", slots(t, pool))
	}
	if starts := architectStarts(t, pool, spParent); starts != 1 {
		t.Fatalf("starts of the root's architect = %d, want one", starts)
	}
	assertWaiting(t, pool, nil)

	seedGate(t, pool, record.DesignGate{Issue: spParent, ArtifactID: "artifact-300", LatestVersion: 1})
	applyFact(t, pool, admission, "gate-approved", intake.DispatchArtifact{Key: spParent, ArtifactID: "artifact-300",
		Kind: intake.DispatchArtifactApproved, Version: 1, Mark: record.EventMark{Seq: 4, At: reviewedAt}, Actor: alice})
	if root := issue(t, pool, spParent); root.Phase != phase.Admitted || holdsSlot(t, pool, spParent) {
		t.Fatalf("the root at its gate's opening = phase %s, holding a slot %t; want admitted holding none while %s is open",
			root.Phase, holdsSlot(t, pool, spParent), spChild)
	}
	if want := []record.BlockedIssue{{Issue: spParent, BlockedBy: []string{spChild}}}; !reflect.DeepEqual(blockedNow(t, pool, admission), want) {
		t.Fatalf("blocked = %#v, want %#v", blockedNow(t, pool, admission), want)
	}
}

func TestARestartBetweenTheMoveAndTheReturnChangesNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	given := "Continue LEGION-300. Issue: LEGION-300. Phase: implementing. Reason: a review asked for changes."
	spSeedParent(t, pool, spParent, phase.Implementing, true, nil)
	seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
	seedStandingEntry(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: "implementer"}, 3, given, fixedNow.Add(-time.Hour))
	seedMirrorChild(t, pool, spChild, "backlog", spParent)

	spPass(t, pool, quiet(t, 2))
	moved := issue(t, pool, spParent)
	if moved.Phase != phase.AwaitingChildren || moved.ChildrenWait == nil || moved.ChildrenWait.Task != given {
		t.Fatalf("the parent after the move = phase %s, held start %+v; want awaiting_children holding implementing on %q", moved.Phase, moved.ChildrenWait, given)
	}

	restarted := quiet(t, 2)
	spPass(t, pool, restarted)
	if again := issue(t, pool, spParent); again.Phase != phase.AwaitingChildren || !sameHeldStart(again.ChildrenWait, moved.ChildrenWait) ||
		again.ChildrenWaitedAt == nil || !again.ChildrenWaitedAt.Equal(*moved.ChildrenWaitedAt) {
		t.Fatalf("the parent after the restarted daemon's first pass = %+v, want it waiting still as the move wrote it, %+v", again, moved)
	}

	spMirror(t, pool, spChild, "done", spParent, 2)
	spPass(t, pool, restarted)
	back := issue(t, pool, spParent)
	if back.Phase != phase.Implementing || back.ChildrenWait != nil {
		t.Fatalf("the parent after its child is done = phase %s, held start %+v; want implementing with nothing held", back.Phase, back.ChildrenWait)
	}
	starts := startsOf(t, pool, spParent)
	if len(starts) != 1 || starts[0].role != claim.RoleImplementer || !strings.HasPrefix(starts[0].task, given) {
		t.Fatalf("starts of %s = %+v, want the implementer's on the task it held", spParent, starts)
	}
}

func sameHeldStart(a, b *record.ChildrenWait) bool {
	return a != nil && b != nil && a.Start == b.Start && a.Task == b.Task && a.Reason == b.Reason && a.Since.Equal(b.Since)
}

func TestAReadmissionClearsTheHeldStart(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	until := fixedNow.Add(time.Hour)
	spWaiting(t, pool, spParent, phase.Testing, "Continue LEGION-300. Issue: LEGION-300. Phase: testing.", acHeldReason, func(issue *record.Issue) {
		issue.Status, issue.LingerUntil, issue.LastDispatchSeq = "backlog", &until, 1
	})

	apply(t, pool, admission, "readmitted", intake.DispatchIssue{Key: spParent, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: spParent, Rank: spParent, HandedOver: true}, engineStub{})

	got := issue(t, pool, spParent)
	if got.Generation != 2 || got.Phase != phase.Admitted || got.ChildrenWait != nil {
		t.Fatalf("the re-admitted root = generation %d, phase %s, held start %+v; want generation 2 at admitted holding nothing",
			got.Generation, got.Phase, got.ChildrenWait)
	}
}
