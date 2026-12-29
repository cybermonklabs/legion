package admit

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func slotlessRoot(t *testing.T, pool *pgxpool.Pool, key string, stands phase.Phase, status, rank string) {
	t.Helper()
	putIssue(t, pool, record.Issue{Key: key, Tree: key, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: testProject, Title: key, Phase: stands, Generation: 1,
		Status: status, DispatchStatus: status, Rank: rank, HandedOver: true, LastDispatchSeq: 1})
	seedMirror(t, pool, key, status)
	seedLifecycle(t, pool, key)
}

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

func theOneStart(t *testing.T, pool *pgxpool.Pool, issue string) midPhaseStart {
	t.Helper()
	starts := startsOf(t, pool, issue)
	if len(starts) != 1 {
		t.Fatalf("the starts of %s = %+v, want the one row the transition wrote", issue, starts)
	}
	return starts[0]
}

func startSlotless(t *testing.T, pool *pgxpool.Pool, key string, stands phase.Phase, role claim.Role, task string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := workflow.StartOrOwe(context.Background(), tx, record.NewStore(), key, record.SuperviseRequest{Op: "start",
			Tree: key, Role: role, Generation: 1, Phase: stands, Task: task, Entry: 1}, fixedNow); err != nil {
			t.Fatalf("write the start of %s: %v", key, err)
		}
	})
}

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

func TestAcceptingRetroAndMergingRunWithNoSlot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seedSlotted(t, pool, "LEGION-100", "A")
	seedSlotted(t, pool, "LEGION-110", "B")

	const accepted = "LEGION-200"
	slotlessRoot(t, pool, accepted, phase.Accepting, "needs_review", "C")
	seedGate(t, pool, record.DesignGate{Issue: accepted, ArtifactID: "spec-200", LatestVersion: 1, ApprovedVersion: new(1)})
	const atWork = "LEGION-300"
	slotlessRoot(t, pool, atWork, phase.Implementing, "in_progress", "D")
	oweMemberStart(t, pool, atWork, atWork, phase.Implementing)

	by, generation, entry := rootArchitectsRead(t, pool, accepted)
	applyFact(t, pool, admission, "sign-off", intake.SignOff{Issue: accepted, By: by, Generation: generation, Entry: entry})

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

	const sentBack = "LEGION-400"
	slotlessRoot(t, pool, sentBack, phase.Accepting, "needs_review", "E")

	by, generation, entry = rootArchitectsRead(t, pool, sentBack)
	applyFact(t, pool, admission, "sent-back", intake.BackwardMove{Issue: sentBack, Requester: claim.RoleArchitect,
		To: phase.Implementing, Reason: "the change needs work the review found", By: by, Generation: generation, Entry: entry})

	if got := issue(t, pool, sentBack); got.Phase != phase.Implementing {
		t.Fatalf("the issue sent back = %#v, want it implementing", got)
	}
	if start := theOneStart(t, pool, sentBack); !start.needsSlot || start.claimable {
		t.Fatalf("the start of %s = %+v, want it marked for a row and held while the cap has none: the work is being written again",
			sentBack, start)
	}
	assertWaiting(t, pool, []string{atWork, sentBack})

	closeTree(t, pool, admission, "first-closed", "LEGION-100", "A")

	if !claimableStart(t, pool, atWork) {
		t.Fatalf("the starts of %s = %+v, want its implementer's task claimable on the row it took", atWork, startsOf(t, pool, atWork))
	}
	if claimableStart(t, pool, sentBack) {
		t.Fatalf("the starts of %s = %+v, want none claimable: the one row that freed went to the issue ahead of it in the line",
			sentBack, startsOf(t, pool, sentBack))
	}

	closeTree(t, pool, admission, "second-closed", "LEGION-110", "B")

	if !holdsSlot(t, pool, sentBack) || !claimableStart(t, pool, sentBack) {
		t.Fatalf("the starts of %s = %+v on rows %#v, want its implementer's task claimable on the row the line gave it",
			sentBack, startsOf(t, pool, sentBack), slots(t, pool))
	}

	t.Run("a retry past the review is written over the queued start", func(t *testing.T) {
		const retried = "LEGION-500"
		slotlessRoot(t, pool, retried, phase.Retro, "in_progress", "F")
		startSlotless(t, pool, retried, phase.Retro, claim.RoleImplementer, "Run the retro.")
		if start := theOneStart(t, pool, retried); start.task != "Run the retro." || start.needsSlot || !start.claimable {
			t.Fatalf("the first start of %s = %+v, want the retro's task, marked for no row and claimable at once", retried, start)
		}

		startSlotless(t, pool, retried, phase.Retro, claim.RoleImplementer, "Run the retro again.")

		start := theOneStart(t, pool, retried)
		if start.role != claim.RoleImplementer || start.task != "Run the retro again." || start.needsSlot || !start.claimable {
			t.Fatalf("the start of %s after the retry = %+v, want the one row the retry wrote over the queued one, carrying the later task: two rows start the retro's worker twice and no fence ends the second",
				retried, start)
		}
	})

	t.Run("a row a live lease holds is not written over", func(t *testing.T) {
		const leased = "LEGION-510"
		slotlessRoot(t, pool, leased, phase.Merging, "in_progress", "G")
		startSlotless(t, pool, leased, phase.Merging, claim.RoleMerger, "Merge the change.")
		leaseStart(t, pool, leased)

		startSlotless(t, pool, leased, phase.Merging, claim.RoleMerger, "Merge the change again.")

		starts := startsOf(t, pool, leased)
		if len(starts) != 2 || starts[0].task != "Merge the change." || starts[1].role != claim.RoleMerger ||
			starts[1].task != "Merge the change again." || starts[1].needsSlot || starts[1].claimable {
			t.Fatalf("the starts of %s = %+v, want the lane's row carrying the task it is delivering and the second start as a row of its own behind it, marked for no row and held while that lease is live",
				leased, starts)
		}
	})

	t.Run("a start that waits for a row is written over no queued one that waits for none", func(t *testing.T) {
		const ahead, behind = "LEGION-520", "LEGION-530"
		slotlessRoot(t, pool, behind, phase.Retro, "in_progress", "H")
		startSlotless(t, pool, behind, phase.Retro, claim.RoleImplementer, "Run the retro.")
		slotlessRoot(t, pool, ahead, phase.Implementing, "in_progress", "I")
		oweMemberStart(t, pool, ahead, ahead, phase.Implementing)

		sentBack := issue(t, pool, behind)
		sentBack.Phase, sentBack.Status, sentBack.DispatchStatus = phase.Implementing, "in_progress", "in_progress"
		putIssue(t, pool, sentBack)
		startSlotless(t, pool, behind, phase.Implementing, claim.RoleImplementer, "Write the change again.")

		starts := startsOf(t, pool, behind)
		if len(starts) != 2 || starts[0].task != "Run the retro." || starts[0].needsSlot ||
			starts[1].task != "Write the change again." || !starts[1].needsSlot || starts[1].claimable {
			t.Fatalf("the starts of %s = %+v, want the retro's row left where it was, which the phase fence ends, and its own row behind it, marked for a row and held while the cap has none",
				behind, starts)
		}
		assertWaiting(t, pool, []string{ahead, behind})
	})
}

func TestAReturnFromAcceptingToReviewingWaitsForASlot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedSlotted(t, pool, "LEGION-100", "A")

	const sentBack = "LEGION-400"
	slotlessRoot(t, pool, sentBack, phase.Accepting, "needs_review", "B")
	by, generation, entry := rootArchitectsRead(t, pool, sentBack)
	applyFact(t, pool, admission, "sent-back-to-review", intake.BackwardMove{Issue: sentBack, Requester: claim.RoleArchitect,
		To: phase.Reviewing, Reason: "the review must read the change again", By: by, Generation: generation, Entry: entry})

	if got := issue(t, pool, sentBack); got.Phase != phase.Reviewing {
		t.Fatalf("the issue sent back = %#v, want it reviewing", got)
	}
	if holdsSlot(t, pool, sentBack) {
		t.Fatalf("rows = %#v, want %s holding none: the cap has no row to give", slots(t, pool), sentBack)
	}
	if start := theOneStart(t, pool, sentBack); start.role != claim.RoleReviewer || !start.needsSlot || start.claimable {
		t.Fatalf("the start of %s = %+v, want the reviewer's, marked for a row and held while the cap has none", sentBack, start)
	}
	assertWaiting(t, pool, []string{sentBack})

	closeTree(t, pool, admission, "first-closed", "LEGION-100", "A")

	if !holdsSlot(t, pool, sentBack) || !claimableStart(t, pool, sentBack) {
		t.Fatalf("the starts of %s = %+v on rows %#v, want the reviewer's task claimable on the row the line gave it",
			sentBack, startsOf(t, pool, sentBack), slots(t, pool))
	}
}

func TestTheRepairReachesAWorkerInASlotlessPhase(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	rows := []struct {
		name      string
		root, key string
		stands    phase.Phase
		role      claim.Role
		started   bool
		why       string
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
		token := putWorkerClaim(t, pool, row.root, row.key, row.role, 1, supervise.StateQueued)
		seedStandingEntry(t, pool, record.PhaseRow{Issue: row.key, Role: row.role, Claim: token}, seededEntry, seededEntryTask(row.key), fixedNow)
		if starts := startsOf(t, pool, row.key); len(starts) != 0 {
			t.Fatalf("the starts of %s before the pass = %+v, want none: the row's own premise", row.key, starts)
		}
	}

	tick(t, pool, quiet(t, len(rows)), "tick")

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
