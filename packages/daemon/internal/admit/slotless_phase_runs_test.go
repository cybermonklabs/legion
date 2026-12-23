package admit

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// slotlessAdmission exercises the existing readers under a named alternate rule. MainRule
// counts all runnable post-review work; only this rule leaves those phases without rows.
func slotlessAdmission(t *testing.T, cap int) *Admission {
	t.Helper()
	rule := ruleWith("main with no slot past the review", func(rule *record.SlotRule) {
		rule.KeepsSlotIn = slices.DeleteFunc(rule.KeepsSlotIn, record.PastReviewSlotPhase)
	})
	a := quiet(t, cap)
	a.engine = workflow.New(record.NewStore(), workflow.Config{Project: testProject,
		Repositories: testRepositories, Steps: a.engine.GatedSteps(), SlotRule: rule, Clock: func() time.Time { return fixedNow }}, silent(), workflowtest.Core)
	return a
}

// slotlessRoot records key as a root of a live tree of its own, standing in stands with the
// Dispatch status that phase shows: its record, its mirror row and its tree lifecycle, open
// under the workflow. It writes no row of the cap's, which is what every reading below is about.
func slotlessRoot(t *testing.T, pool *pgxpool.Pool, key string, stands phase.Phase, status, rank string) {
	t.Helper()
	putIssue(t, pool, record.Issue{Key: key, Tree: key, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: testProject, Title: key, Phase: stands, Generation: 1,
		Status: status, DispatchStatus: status, Rank: rank, HandedOver: true, LastDispatchSeq: 1})
	seedMirror(t, pool, key, status)
	seedLifecycle(t, pool, key)
}

// runStart finishes the oldest supervise start row of issue, as that row's lifecycle lane does
// once it has delivered the task, and tells the workflow core the start reached its claim where the
// row carries the core's owed effect, as the lane's delivery does (the daemon's owedDelivered): every
// start of a step is the core's to owe, and an owe nothing reports delivered stays
// owed, so the core answers a later start of the task at that place "already owed". A lane runs one
// row of an issue at a time, oldest first (record.Store's outboxInOrder), so a reading of what the
// next start may do runs the start before it first. The delivery's core event takes the project
// barrier (workflowcore's LockComposition), so its transaction is one the runner opens
// (store.TransactScoped), as the daemon's owed delivery's is.
func runStart(t *testing.T, pool *pgxpool.Pool, issue string) {
	t.Helper()
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	if err := store.TransactScoped(context.Background(), testpg.ForProject(pool), "the test's delivery of a start", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		var id, owed int64
		if err := tx.QueryRow(ctx, `select id, coalesce((payload->>'owedEffect')::bigint, 0) from outbox where issue = $1 and kind = 'supervise'
			and payload->>'op' = 'start' order by id limit 1`, issue).Scan(&id, &owed); err != nil {
			return fmt.Errorf("read the oldest start of %s: %w", issue, err)
		}
		if err := record.NewStore().FinishOutbox(ctx, tx, id, ""); err != nil {
			return fmt.Errorf("finish the start %d of %s: %w", id, issue, err)
		}
		return engine.OwedStartFinished(ctx, tx, record.OwedStart{Issue: issue, OwedEffect: owed})
	}); err != nil {
		t.Fatal(err)
	}
}

// theOneStart is the one supervise start row issue holds, which every reading of a start below
// is written over: a phase worker's start is one row that carries its task (workflow.StartOrOwe).
func theOneStart(t *testing.T, pool *pgxpool.Pool, issue string) midPhaseStart {
	t.Helper()
	starts := startsOf(t, pool, issue)
	if len(starts) != 1 {
		t.Fatalf("the starts of %s = %+v, want the one row the transition wrote", issue, starts)
	}
	return starts[0]
}

// startSlotless sends an entry's explicit task through the engine's existing owed-entry path,
// so transition and retry rows use the calling test's actual SlotRule.
func startSlotless(t *testing.T, pool *pgxpool.Pool, engine *workflow.Engine, key string, role claim.Role, task string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		issue, err := records.Issue(t.Context(), tx, key)
		if err != nil || issue == nil {
			t.Fatalf("read %s: %v", key, err)
		}
		scope, err := engine.PromotedScope(t.Context(), tx, *issue, role)
		if err != nil {
			t.Fatal(err)
		}
		run, err := recordtest.SeedEntry(t.Context(), tx, records, key, role, record.RunEntry{Entry: 1, Task: task}, fixedNow)
		if err != nil {
			t.Fatal(err)
		}
		if err := engine.SendOwedEntry(t.Context(), tx, scope, role, run); err != nil {
			t.Fatalf("write the start of %s: %v", key, err)
		}
	})
}

// leaseStart puts a live lease on the one start row issue holds, as the lifecycle lane does when
// it takes that row to deliver the task on it.
func leaseStart(t *testing.T, pool *pgxpool.Pool, issue string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		tag, err := tx.Exec(context.Background(), `update outbox set lease_token = 'lane', lease_until = $2
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, issue, fixedNow.Add(time.Hour))
		if err != nil {
			t.Fatalf("take the lane's lease on the start of %s: %v", issue, err)
		}
		if tag.RowsAffected() != 1 {
			t.Fatalf("the lane's lease took %d rows of %s, want the one start it holds", tag.RowsAffected(), issue)
		}
	})
}

// Under the explicit slotless-past-review rule, post-review starts need no row. A permit
// still survives a move back into implementing, so that continuation restores its row above a
// full ceiling. A genuinely unpermitted owed start, seeded after cutover, still waits for first
// admission. The retry and live-lease controls below preserve the outbox's coalescing fences.
//
// The subtests that close it read what such a start is written as. An issue holds one pending
// start however many starts a worker in accepting, retro or merging is written — an operator's
// retry of a held retro goes over the queued row rather than beside it — because two rows would
// start that worker twice for one assignment and no fence of the outbox's would end the second.
// The control beside it is the row a lane already holds, which is left alone with the task it is
// delivering. The last reads where the rule stops: a start that waits for a row is written over
// no queued start that waits for none, since the place in the line belongs to the row that
// waits, and the two never name one phase, so the outbox's phase fence ends the stale one.
func TestAcceptingRetroAndMergingRunWithNoSlot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := slotlessAdmission(t, 2)
	// The cap's two rows, held by two trees already at work.
	seedSlotted(t, pool, "LEGION-100", "A")
	seedSlotted(t, pool, "LEGION-110", "B")

	// The issue the architect accepts. Its design gate stands open, so the READY its merger
	// builds is held by nobody.
	const accepted = "LEGION-200"
	slotlessRoot(t, pool, accepted, phase.Accepting, "needs_review", "C")
	seedGate(t, pool, record.DesignGate{Issue: accepted, ArtifactID: "spec-200", LatestVersion: 1, ApprovedVersion: new(1)})
	const atWork, sentBack = "LEGION-300", "LEGION-400"
	slotlessRoot(t, pool, sentBack, phase.Accepting, "needs_review", "E")

	by, generation, entry := rootArchitectsRead(t, pool, accepted)
	applyFact(t, pool, admission, "sign-off", intake.SignOff{Issue: accepted, By: by, Generation: generation, Entry: entry})
	// This new owed work did not exist at cutover and has no admission permit.
	slotlessRoot(t, pool, atWork, phase.Implementing, "in_progress", "D")
	oweMemberStart(t, pool, atWork, atWork, phase.Implementing)

	if got := issue(t, pool, accepted); got.Phase != phase.Retro {
		t.Fatalf("the accepted issue = %#v, want it in retro: the acceptance is its task's last step (it walks the default plan its seed writes), and the sign-off moves it there", got)
	}
	if holdsSlot(t, pool, accepted) {
		t.Fatalf("rows = %#v, want %s holding none: its work is past its review", slots(t, pool), accepted)
	}
	if start := theOneStart(t, pool, accepted); start.role != claim.RoleImplementer || start.needsSlot || !start.claimable {
		t.Fatalf("the retro start of %s = %+v, want the implementer's, marked for no row and claimable at once", accepted, start)
	}
	if claimableStart(t, pool, atWork) {
		t.Fatalf("the starts of %s = %+v, want none claimable in the same reading: it is at work, it holds no row and the cap has none to give",
			atWork, startsOf(t, pool, atWork))
	}

	// The retro's own worker reports it finished, which starts the merger.
	runStart(t, pool, accepted)
	applyFact(t, pool, admission, "retro-complete", intake.HandoffComplete{Issue: accepted, Role: claim.RoleImplementer,
		Generation: 1, Claim: roleToken(t, accepted, claim.RoleImplementer), Commit: "retro-head"})

	if got := issue(t, pool, accepted); got.Phase != phase.Merging {
		t.Fatalf("the accepted issue = %#v, want it merging: its retro completion moves it there", got)
	}
	if holdsSlot(t, pool, accepted) {
		t.Fatalf("rows = %#v, want %s holding none in merging either", slots(t, pool), accepted)
	}
	if start := theOneStart(t, pool, accepted); start.role != claim.RoleMerger || start.needsSlot || !start.claimable {
		t.Fatalf("the merging start of %s = %+v, want the merger's, marked for no row and claimable at once", accepted, start)
	}

	// Merging is the last phase of the work past the review: its merger merges the head it read
	// and that merge closes the issue, so there is no further phase for a row to be asked for.

	// Moving a permitted run back into a row-keeping phase restores capacity immediately.

	by, generation, entry = rootArchitectsRead(t, pool, sentBack)
	applyFact(t, pool, admission, "sent-back", intake.BackwardMove{Issue: sentBack, Requester: claim.RoleArchitect,
		To: phase.Implementing, Reason: "the change needs work the review found", By: by, Generation: generation, Entry: entry})

	if got := issue(t, pool, sentBack); got.Phase != phase.Implementing {
		t.Fatalf("the issue sent back = %#v, want it implementing", got)
	}
	if start := theOneStart(t, pool, sentBack); !start.needsSlot || !start.claimable {
		t.Fatalf("the continuation start of %s = %+v, want its row restored above the ceiling", sentBack, start)
	}
	assertWaiting(t, pool, []string{atWork})

	// First-admission work remains queued until the active count falls below the ceiling.
	closeTree(t, pool, admission, "first-closed", "LEGION-100", "A")

	if claimableStart(t, pool, atWork) {
		t.Fatalf("the unpermitted start of %s ran while the ceiling was still full", atWork)
	}
	if !claimableStart(t, pool, sentBack) {
		t.Fatalf("the permitted continuation of %s lost its claimable start", sentBack)
	}

	closeTree(t, pool, admission, "second-closed", "LEGION-110", "B")

	if !holdsSlot(t, pool, sentBack) || !claimableStart(t, pool, sentBack) {
		t.Fatalf("the starts of %s = %+v on rows %#v, want its implementer's task claimable on the row the line gave it",
			sentBack, startsOf(t, pool, sentBack), slots(t, pool))
	}
	if !claimableStart(t, pool, atWork) {
		t.Fatalf("the unpermitted owed start of %s did not run after capacity freed", atWork)
	}

	// An operator's retry of a worker held past its review writes a second start while the first
	// is still queued and no lane holds it, and the two are one row: the retry takes the place of
	// the row the issue already holds, which waits for what it waits for — nothing
	// (record.Store.EnqueueStart). Two rows would start the worker twice for one piece of work,
	// and no fence of the outbox's would end the second — the phase, generation and entry fences
	// end a row that serves a phase the issue has left, an older generation or an entry a later
	// one has passed, and both of these serve the phase the issue stands in, at its own
	// generation, and the retry sends the entry the row already names.
	t.Run("a retry past the review is written over the queued start", func(t *testing.T) {
		const retried = "LEGION-500"
		slotlessRoot(t, pool, retried, phase.Retro, "in_progress", "F")
		startSlotless(t, pool, admission.engine, retried, claim.RoleImplementer, "Run the retro.")
		if start := theOneStart(t, pool, retried); start.task != "Run the retro." || start.needsSlot || !start.claimable {
			t.Fatalf("the first start of %s = %+v, want the retro's task, marked for no row and claimable at once", retried, start)
		}

		startSlotless(t, pool, admission.engine, retried, claim.RoleImplementer, "Run the retro again.")

		start := theOneStart(t, pool, retried)
		if start.role != claim.RoleImplementer || start.task != "Run the retro again." || start.needsSlot || !start.claimable {
			t.Fatalf("the start of %s after the retry = %+v, want the one row the retry wrote over the queued one, carrying the later task: two rows start the retro's worker twice and no fence ends the second",
				retried, start)
		}
	})

	// The control the rule has always had, which this must leave standing: a row a live lease
	// holds is left alone, because its lane is delivering the task under it, so the second start
	// is a row of its own, behind the lane's while that lease is live (the outbox's own lane
	// rule, store.go's outboxLaneFree).
	t.Run("a row a live lease holds is not written over", func(t *testing.T) {
		const leased = "LEGION-510"
		slotlessRoot(t, pool, leased, phase.Merging, "in_progress", "G")
		startSlotless(t, pool, admission.engine, leased, claim.RoleMerger, "Merge the change.")
		leaseStart(t, pool, leased)

		startSlotless(t, pool, admission.engine, leased, claim.RoleMerger, "Merge the change again.")

		starts := startsOf(t, pool, leased)
		if len(starts) != 2 || starts[0].task != "Merge the change." || starts[1].role != claim.RoleMerger ||
			starts[1].task != "Merge the change again." || starts[1].needsSlot || starts[1].claimable {
			t.Fatalf("the starts of %s = %+v, want the lane's row carrying the task it is delivering and the second start as a row of its own behind it, marked for no row and held while that lease is live",
				leased, starts)
		}
	})

	// Where the rule stops: a start that waits for a row is written over no queued start of
	// accepting, retro or merging, and none over it. The two never name one phase, so the outbox's
	// phase fence ends the one the issue has left; what writing over it would cost is the
	// waiting line, whose place belongs to the row that waits, and the issue would stand in it
	// from the moment a row it never waited on was queued, ahead of one that came to wait
	// before it (record.Store.EnqueueStart).
	t.Run("a start that waits for a row is written over no queued one that waits for none", func(t *testing.T) {
		const ahead, behind = "LEGION-520", "LEGION-530"
		slotlessRoot(t, pool, behind, phase.Retro, "in_progress", "H")
		startSlotless(t, pool, admission.engine, behind, claim.RoleImplementer, "Run the retro.")
		slotlessRoot(t, pool, ahead, phase.Implementing, "in_progress", "I")
		oweMemberStart(t, pool, ahead, ahead, phase.Implementing)

		// The architect sends the retro's work back to implementing, whose start waits for a row.
		sentBack := issue(t, pool, behind)
		sentBack.Phase, sentBack.Status, sentBack.DispatchStatus = phase.Implementing, "in_progress", "in_progress"
		putIssue(t, pool, sentBack)
		startSlotless(t, pool, admission.engine, behind, claim.RoleImplementer, "Write the change again.")

		starts := startsOf(t, pool, behind)
		if len(starts) != 2 || starts[0].task != "Run the retro." || starts[0].needsSlot ||
			starts[1].task != "Write the change again." || !starts[1].needsSlot || starts[1].claimable {
			t.Fatalf("the starts of %s = %+v, want the retro's row left where it was, which the phase fence ends, and its own row behind it, marked for a row and held while the cap has none",
				behind, starts)
		}
		assertWaiting(t, pool, []string{ahead, behind})
	})
}

// A return from acceptance to review continues the same run above the ceiling, without
// displacing the existing holder or waiting for rank readmission.
func TestAReturnFromAcceptingToReviewingContinuesAboveTheCeiling(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	// The cap's one row, held by a tree already at work.
	seedSlotted(t, pool, "LEGION-100", "A")

	const sentBack = "LEGION-400"
	slotlessRoot(t, pool, sentBack, phase.Accepting, "needs_review", "B")
	by, generation, entry := rootArchitectsRead(t, pool, sentBack)
	applyFact(t, pool, admission, "sent-back-to-review", intake.BackwardMove{Issue: sentBack, Requester: claim.RoleArchitect,
		To: phase.Reviewing, Reason: "the review must read the change again", By: by, Generation: generation, Entry: entry})

	if got := issue(t, pool, sentBack); got.Phase != phase.Reviewing {
		t.Fatalf("the issue sent back = %#v, want it reviewing", got)
	}
	assertRowHolders(t, pool, "LEGION-100", sentBack)
	if start := theOneStart(t, pool, sentBack); start.role != claim.RoleReviewer || !start.needsSlot || !start.claimable {
		t.Fatalf("the start of %s = %+v, want the reviewer's start claimable on its restored row", sentBack, start)
	}
	assertWaiting(t, pool, nil)

	closeTree(t, pool, admission, "first-closed", "LEGION-100", "A")

	if !holdsSlot(t, pool, sentBack) || !claimableStart(t, pool, sentBack) {
		t.Fatalf("the starts of %s = %+v on rows %#v, want the reviewer's task claimable on the row the line gave it",
			sentBack, startsOf(t, pool, sentBack), slots(t, pool))
	}
}

// Under an explicit rule that keeps no row past review, the repair still reaches a permitted
// retro or merge without a row. Its unpermitted implementing control still waits for admission.
// The retro's implementer and the merger are started again, exactly as a row holder's worker is,
// and nothing else would ever start them: the start their transition wrote has been finished
// without acting, so the entry their runs stand on is one their claim was never given
// (workflow.OwedEntry), which is what a worker that lost its task is on the entry model.
//
// What the repair does not reach is an issue at work that holds no row, because it waits in the
// line for one and starting it would put a worker to work on an issue the cap has not admitted.
func TestTheRepairReachesAWorkerInASlotlessPhase(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	firstAdmissionProject(t, pool, testProject)
	rows := []struct {
		name string
		// root and key are the tree's root and the member whose worker lost its task.
		root, key string
		stands    phase.Phase
		role      claim.Role
		// started is whether the pass starts that worker again.
		started bool
		why     string
	}{
		{name: "retro", root: "LEGION-710", key: "LEGION-711", stands: phase.Retro, role: claim.RoleImplementer, started: true,
			why: "the retro has a worker with work and holds no row, so the repair is the only thing that would ever start it again"},
		{name: "merging", root: "LEGION-720", key: "LEGION-721", stands: phase.Merging, role: claim.RoleMerger, started: true,
			why: "the merger has work while no closed design gate holds its READY (record.AtWork), and it holds no row either"},
		{name: "at work with no row", root: "LEGION-730", key: "LEGION-731", stands: phase.Implementing, role: claim.RoleImplementer,
			why: "an issue at work that holds no row waits in the line for one, and a repair that started its worker would put it to work on a row the cap never gave"},
	}
	for _, row := range rows {
		seedTreeAndMember(t, pool, row.root, row.key, row.stands, 1, false)
		if row.started {
			takeSlot(t, pool, row.key)
			inTx(t, pool, func(tx pgx.Tx) {
				if err := record.NewStore().ReleaseSlot(t.Context(), tx, row.key); err != nil {
					t.Fatal(err)
				}
			})
		}
		// A worker the daemon suspended holds no task it still works, and its claim was queued no
		// task of the entry its run stands on, which is the state this repair exists for.
		token := putWorkerClaim(t, pool, row.root, row.key, row.role, 1, supervise.StateSuspended, supervise.SuspendedByDaemon)
		seedStandingEntry(t, pool, record.PhaseRow{Issue: row.key, Role: row.role, Claim: token}, seededEntry, seededEntryTask(row.key), fixedNow)
		if starts := startsOf(t, pool, row.key); len(starts) != 0 {
			t.Fatalf("the starts of %s before the pass = %+v, want none: the row's own premise", row.key, starts)
		}
	}

	tick(t, pool, slotlessAdmission(t, len(rows)), "tick")

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if holdsSlot(t, pool, row.key) {
				t.Fatalf("rows = %#v, want %s holding none: no pass grants one here, and the repair reads none", slots(t, pool), row.key)
			}
			starts := startsOf(t, pool, row.key)
			if !row.started {
				if len(starts) != 0 {
					t.Fatalf("the starts of %s after the pass = %+v, want none: %s", row.key, starts, row.why)
				}
				return
			}
			if len(starts) != 1 || starts[0].role != row.role || starts[0].task == "" || starts[0].needsSlot || !starts[0].claimable {
				t.Fatalf("the starts of %s after the pass = %+v, want the %s one, carrying its task, marked for no row and claimable at once: %s",
					row.key, starts, row.role, row.why)
			}
		})
	}
}
