package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// openStepRuns is how many runs of key the store holds open (step_starts).
func openStepRuns(t *testing.T, pool *pgxpool.Pool, key string) int {
	t.Helper()
	var open int
	if err := pool.QueryRow(t.Context(), `select count(*) from step_starts where issue = $1 and run = 'open'`, key).Scan(&open); err != nil {
		t.Fatalf("read the open runs of %s: %v", key, err)
	}
	return open
}

// countStart starts the step key stands at as the workflow's own start of it does (StartStepRecord),
// in a fact of its own that the engine settles, so the run it opens is one the store counts.
func countStart(t *testing.T, pool *pgxpool.Pool, engine intake.Handler, key string) {
	t.Helper()
	stored := issue(t, pool, key)
	workflowEngine := engine.(*workflow.Engine)
	ctx := workflowEngine.OpenFact(context.Background())
	inTx(t, pool, func(tx pgx.Tx) {
		if err := workflowEngine.StartStepRecord(ctx, tx, stored); err != nil {
			t.Fatalf("start the step of %s: %v", key, err)
		}
		if err := workflowEngine.SettleFact(ctx, tx); err != nil {
			t.Fatalf("settle the start of %s: %v", key, err)
		}
	})
}

// settleWithNoOperation runs write in a transaction of its own that takes the lock every fact
// applies under and settles as a fact does, with no admission operation in it, as the outbox's
// drop of a hand-over fence settles (internal/daemon's outbox.settling).
func settleWithNoOperation(t *testing.T, pool *pgxpool.Pool, admission *Admission, write func(context.Context, pgx.Tx) error) {
	t.Helper()
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), countedFixturePool(pool), func(ctx context.Context, tx pgx.Tx) error {
		ctx, settle := intake.OpenSettlers(ctx, admission)
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return err
		}
		if err := write(ctx, tx); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatalf("the settled write: %v", err)
	}
}

// A person closes the last open child of a parent that waits on its children, and that child's
// step run is open: the child works on in implementing, its row given back while it waits on a
// prerequisite. The close ends the parent's wait, so it runs the pass in its own transaction and
// the parent takes its row back above the full ceiling (restoreContinuations). The close's
// settlement then ends the child's run, a write of step_starts, which a judgement reads, so the
// read the pass ended on no longer stands. The settlement judges that read with the issues its own
// writes named read again by key (refreshWritten), and reads the project no more.
func TestASettlementThatEndsARunJudgesThePassReadRefreshedByKey(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	const prerequisite = "LEGION-399"
	spSeedParent(t, pool, spParent, phase.Implementing, true, nil)
	seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
	spSeedPhase(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: "implementer", Entry: 3,
		EntryTask: "Continue LEGION-300. Issue: LEGION-300. Phase: implementing.", EntryRaisedAt: fixedNow.Add(-time.Hour)})
	spPass(t, pool, admission)
	parent := spParent
	putIssue(t, pool, record.Issue{Key: spChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: spChild, Tree: spParent, Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: spChild, LastDispatchSeq: 1})
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := record.NewStore().GrantRunPermit(t.Context(), tx, spChild, record.RunPermit{Generation: 1, GrantedAt: fixedNow,
			Source: record.RunPermitAdmission}); err != nil {
			t.Fatal(err)
		}
	})
	releaseForWaitAt(t, pool, spChild, fixedNow.Add(-time.Hour))
	seedMirrorChild(t, pool, spChild, "in_progress", spParent, prerequisite)
	seedMirror(t, pool, prerequisite, "in_progress")
	countStart(t, pool, admission.engine, spChild)
	seedWaiting(t, pool, spFiller, "A")
	spPass(t, pool, admission)
	if got := issue(t, pool, spParent); got.Phase != phase.AwaitingChildren || !record.Continues(got) || holdsSlot(t, pool, spParent) {
		t.Fatalf("%s = phase %s, permit %+v, holding a row %t; want a permitted run waiting on its child with no row",
			spParent, got.Phase, got.RunPermit, holdsSlot(t, pool, spParent))
	}
	assertRowHolders(t, pool, spFiller)
	if open := openStepRuns(t, pool, spChild); open != 1 {
		t.Fatalf("%s holds %d open runs before its close, want its implementer's one", spChild, open)
	}

	// The close's own pass reads the project twice: its first read and the re-read after
	// childrenWaits takes the parent back, then the parent it gave a row back read again by key
	// (refreshWritten). Its settlement, which ends the child's run, reads it no more, and its
	// judgement is that of a fresh read of the transaction: the settlement refreshes the issues
	// its writes named by key (finalJudgementSince).
	reads := countReads(admission)
	factToTheFinalJudgement(t, pool, admission, reads, intake.DispatchIssue{
		Key: spChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "done",
		Title: spChild, Parent: spParent, Rank: "z",
	}, nil)
	if reads.live != 2 {
		t.Fatalf("the child's close read the project %d times, want 2: its settlement refreshes the pass's read by key", reads.live)
	}
	if open := openStepRuns(t, pool, spChild); open != 0 {
		t.Fatalf("%s holds %d open runs after its close, want its run ended by the close's settlement", spChild, open)
	}
	assertRowHolders(t, pool, spParent, spFiller)
	onItsSlot(t, pool, spParent, claim.RoleImplementer, "the child's close gives the parent its row in its own commit")
}

// The outbox drops a hand-over fence that a person's move superseded, in a transaction of its own
// that settles as a fact does, with no admission operation in it. The drop names its issue
// (record.IssuesWritten) and starts no retro, so its settlement owes no slot
// (workflow.SlotOwedInFact) and reads nothing of the project.
func TestASettlementWithNoOperationThatOwesNoSlotReadsNoProject(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	const root, member = "LEGION-100", "LEGION-101"
	seedSlotted(t, pool, root, "A")
	capMember(t, pool, root, member, phase.Merging, "merging", "B")
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutHandover(t.Context(), tx, record.Handover{Issue: member, Tree: root, Generation: 1}); err != nil {
			t.Fatal(err)
		}
	})
	reads := countReads(admission)
	settleWithNoOperation(t, pool, admission, func(ctx context.Context, tx pgx.Tx) error {
		return admission.store.DeleteHandoverAt(ctx, tx, member, root, 1)
	})
	if reads.live != 0 {
		t.Fatalf("the fence drop's settlement read the project %d times, want 0: it owes no slot and ran no admission operation", reads.live)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if fence, err := record.NewStore().Handover(t.Context(), tx, member); err != nil || fence != nil {
			t.Fatalf("the fence of %s after its drop = %+v, %v; want none", member, fence, err)
		}
	})
}

// A write that settles with no admission operation in it can release a parent held before its
// retro: the write names a member of the parent's tree, and the settlement starts the retro of a
// held parent nothing holds any longer (workflow's releaseHeldParents), a start whose phase keeps
// a slot (workflow.SlotOwedInFact). The settlement gives the parent's permit its row back at that
// commit (restoreContinuations), so the retro's start is claimable then. It reads the project
// once, and the read after the restore is that read with the parent read again by key
// (refreshWritten).
func TestASettlementWithNoOperationGivesTheRetroItStartsItsRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := pwAdmission(t, 2)
	const parent, child = "LEGION-610", "LEGION-611"
	reviewedRoot(t, pool, parent, 0)
	seedKeptSlotPlan(t, pool, parent, 2, "implementer", "reviewer")
	midPhaseChild(t, pool, parent, child, phase.Implementing, "in_progress")
	seedMirrorChild(t, pool, child, "in_progress", parent)
	pwApplied(t, pool, admission, "github", "approval-of-parent", pwReview("APPROVED", "the change is right"))
	assertHeldForChildren(t, pool, parent, "after the approving fact")
	if !record.Continues(issue(t, pool, parent)) || holdsSlot(t, pool, parent) {
		t.Fatalf("%s = permit %+v, holding a row %t; want a permitted run held before its retro with no row",
			parent, issue(t, pool, parent).RunPermit, holdsSlot(t, pool, parent))
	}
	// The child leaves the workflow with no fact, so no settlement or pass releases the parent
	// before the write below.
	closed := issue(t, pool, child)
	closed.Phase, closed.Status, closed.DispatchStatus = phase.Done, "done", "done"
	putIssue(t, pool, closed)
	spMirror(t, pool, child, "done", parent, 2)
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if err := records.ReleaseSlot(t.Context(), tx, child); err != nil {
			t.Fatal(err)
		}
		if err := records.PutHandover(t.Context(), tx, record.Handover{Issue: child, Tree: parent, Generation: 1}); err != nil {
			t.Fatal(err)
		}
	})
	assertHeldForChildren(t, pool, parent, "before the write that names its child")

	reads := countReads(admission)
	settleWithNoOperation(t, pool, admission, func(ctx context.Context, tx pgx.Tx) error {
		return admission.store.DeleteHandoverAt(ctx, tx, child, parent, 1)
	})
	if reads.live != 1 {
		t.Fatalf("the settlement that gave the retro its row read the project %d times, want 1: it owes a slot and refreshes the restored parent by key", reads.live)
	}
	assertRetroStarted(t, pool, parent, "when the write's settlement released it")
	keptAdmittedNow(t, pool, parent)
	assertRowHolders(t, pool, parent)
	onItsSlot(t, pool, parent, claim.RoleImplementer, "the row is back in the commit that starts the retro")
}

// A root of a tree of its own whose spec step rests on a parent's approval stands two levels below
// that parent in Dispatch, under a done child of the parent, so the parent passed its last step
// held before its retro for that root alone. The root's close ends no recorded run's wait: the
// keys it wrote and mirrored are the root's own, the copy names the done child above it, and the
// held parent is neither (record.Store.WaitsEndedBy). So the close owes its pass and runs none. Its
// leave ends the rest on the parent (workflow's restEnded), and its settlement starts the parent's
// retro, a start whose phase keeps a slot (workflow.SlotOwedInFact). The settlement gives the
// parent's permit its row back in the close's own commit (restoreContinuations), so the retro's
// start is claimable then, and it reads the project once to do it.
func TestASettlementOfAFactThatRanNoPassGivesTheRetroItStartsItsRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := pwAdmission(t, 2)
	const parent, between, resting = "LEGION-620", "LEGION-621", "LEGION-622"
	reviewedRoot(t, pool, parent, 0)
	seedKeptSlotPlan(t, pool, parent, 2, "implementer", "reviewer")
	seedMirrorChild(t, pool, between, "done", parent)
	above := between
	seedSlottedInPhase(t, pool, testProject, resting, "C", phase.Implementing, func(root *record.Issue) {
		root.Parent, root.DispatchStatus, root.LastDispatchSeq = &above, "in_progress", 1
	})
	seedMirrorChild(t, pool, resting, "in_progress", between)
	seedGate(t, pool, record.OpenOnBasis(record.DesignGate{Issue: resting, ArtifactID: "artifact-" + resting, LatestVersion: 2},
		record.GateBasis{Issue: parent, ArtifactID: "spec-" + parent, Version: 1, Approval: record.EventMark{Seq: 40, At: fixedNow},
			Approver: "user:alice", Serves: []string{"dispatch://" + parent + "/spec#b-p1@v1"}, RegisteredAt: fixedNow}))
	pwApplied(t, pool, admission, "github", "approval-of-parent", pwReview("APPROVED", "the change is right"))
	assertHeldForChildren(t, pool, parent, "after the approving fact")
	if !record.Continues(issue(t, pool, parent)) || holdsSlot(t, pool, parent) {
		t.Fatalf("%s = permit %+v, holding a row %t; want a permitted run held before its retro with no row",
			parent, issue(t, pool, parent).RunPermit, holdsSlot(t, pool, parent))
	}

	owed, paid := owedCounts(admission)
	reads := countReads(admission)
	const closed = "resting-root-closes"
	if result, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "dispatch", closed, intake.DispatchIssue{Key: resting, ResolvedRepo: "acme/widgets",
		Seq: 2, Type: "issue.closed", Status: "done", Title: resting, Parent: between, Rank: "C", HandedOver: true},
		Handlers(record.NewStore(), testProject, admission.engine, admission)...); err != nil || result.Refusal != nil {
		t.Fatalf("close %s = %+v, %v", resting, result.Refusal, err)
	}
	if gotOwed, gotPaid := owedCounts(admission); gotOwed != owed+1 || gotPaid != paid {
		t.Fatalf("the close left owed %d and paid %d, want owed %d and paid %d: it ends no recorded run's wait, so it owes its pass and runs none",
			gotOwed, gotPaid, owed+1, paid)
	}
	assertRetroStarted(t, pool, parent, "when the close's settlement released it")
	if !holdsSlot(t, pool, parent) {
		t.Fatalf("slots after the close = %+v, want %s holding a row: the settlement that starts its retro gives its permit the row",
			slots(t, pool), parent)
	}
	returnedInFact(t, pool, parent, closed)
	onItsSlot(t, pool, parent, claim.RoleImplementer, "the row is back in the commit that starts the retro")
	if reads.live != 1 {
		t.Fatalf("the close read the project %d times, want 1: its settlement reads it once for the slot the retro's start owes, "+
			"and its own operation ran no pass", reads.live)
	}
}
