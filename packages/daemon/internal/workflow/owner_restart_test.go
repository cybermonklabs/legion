package workflow

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// childAtOwnersStep records LEGION-208's tree with its child LEGION-209 at step 1 of its plan
// `implementer:owner reviewer` and starts that step, which opens its run and tells the child's own
// architect its owner-step. The start runs as the promotion's does, with no boot pass before it: a
// boot pass would open the step's uncounted run first, and the start would then find it running.
func childAtOwnersStep(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
	t.Helper()
	stepRoot(t, pool, phase.Implementing)
	child := stepChild(t, pool, "LEGION-209", phase.Implementing, nil)
	seedStepsAt(t, pool, child.Key, child.Generation, 1, nil, "implementer:owner", "reviewer")
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, child.Key)
		if err != nil {
			return err
		}
		return engine.StartStepRecord(ctx, tx, *issue)
	})
	return child
}

// ownerAtItsStep records LEGION-208's tree with its child LEGION-209 at step 1 of its plan
// `implementer:owner reviewer`: the step started, which opened its run and told the child's own
// architect its owner-step, that notice gone (delivered, or finished undelivered), and the child's
// own architect's claim failed.
func ownerAtItsStep(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
	t.Helper()
	child := childAtOwnersStep(t, pool, engine)
	if told := ownerSteps(t, pool, child.Key); len(told) != 1 {
		t.Fatalf("the child's step start told %+v, want one owner-step on the child", told)
	}
	dropNotices(t, pool, child.Key)
	seedIssuesArchitect(t, pool, child.Key, supervise.StateFailed, "")
	return child
}

// ownerFailed applies the n-th failure of key's own architect's claim: its launches never
// registered, until they ran out.
func ownerFailed(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, n int) {
	t.Helper()
	applyOwned(t, pool, engine, fmt.Sprintf("owner-failed-%d", n), intake.ClaimFailed{Issue: key, Role: claim.RoleArchitect,
		Reason: "launch failures ran out", Cause: supervise.CauseNeverRegistered})
}

// startsRan is the outbox running every start key's outbox holds: each row is gone, as a run that
// succeeds deletes it.
func startsRan(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `delete from outbox where kind = 'supervise' and issue = $1 and payload->>'op' = 'start'`, key); err != nil {
		t.Fatalf("run the starts of %s: %v", key, err)
	}
}

// lastWorkerDied is the reason of the newest worker-died key's outbox holds.
func lastWorkerDied(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	died := noticesOf(t, pool, key, "worker-died")
	if len(died) == 0 {
		t.Fatalf("%s's outbox holds no worker-died", key)
	}
	return died[len(died)-1].Reason
}

// A child's own architect that fails while its child stands at a step of its own, which only that
// architect reports (complete_step takes the report from the child's own architect alone), is
// started again at once: no phase start comes while the child stands there, and the start the
// child's next phase start would queue (reviveArchitect) would never come. The start is the plain
// one a phase start queues (childArchitectStart), and the worker-died tells the architect above
// that it runs again. The launch's ready tells the owner its step again (the catch-up's owed step)
// where its session has not had the step's owner-step, as here: that notice never reached a
// session.
//
// The control is a child at a step its owner does not do: its architect's failure queues no start
// and says the next phase start brings it back, as before.
func TestAChildsOwnArchitectThatFailsAtItsOwnStepIsStartedAgainAndToldTheStep(t *testing.T) {
	t.Parallel()
	t.Run("at the owner's step", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		child := ownerAtItsStep(t, pool, engine)

		ownerFailed(t, pool, engine, child.Key, 1)
		if got, want := architectStartsOf(t, pool, child.Key), []record.SuperviseRequest{plainArchitectStart(child.Generation)}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the child's architect starts after its failure at its own step = %#v, want the plain start %#v", got, want)
		}
		if got := lastWorkerDied(t, pool, child.Key); got == "" {
			t.Fatalf("the child's architect's failure at its own step wrote no worker-died")
		}

		claimReady(t, pool, engine, child.Key, claim.RoleArchitect, 2)
		if told := ownerSteps(t, pool, child.Key); len(told) != 1 || told[0].Role != claim.RoleImplementer {
			t.Fatalf("the restarted owner's ready told %+v, want its owner-step of step 1 again", told)
		}
	})

	t.Run("at a worker's step", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		stepRoot(t, pool, phase.Implementing)
		child := stepChild(t, pool, "LEGION-209", phase.Reviewing, nil)
		seedStepsAt(t, pool, child.Key, child.Generation, 2, nil, "implementer:owner", "reviewer")
		seedIssuesArchitect(t, pool, child.Key, supervise.StateFailed, "")

		ownerFailed(t, pool, engine, child.Key, 1)
		if got := architectStartsOf(t, pool, child.Key); len(got) != 0 {
			t.Fatalf("the child's architect starts after its failure at the reviewer's step = %#v, want none: the next phase start brings it back", got)
		}
		if got := lastWorkerDied(t, pool, child.Key); got == "" {
			t.Fatalf("the child's architect's failure at the reviewer's step wrote no worker-died")
		}
	})
}

// The daemon starts a failed owner again at each failure at its own step, with no count of
// restarts (R2): a child's own architect that fails four times at its `implementer:owner` step in
// one run is started again four times, and each failure tells the architect above in a worker-died
// that says the daemon starts it again now; none goes to the controller. A second report while
// the first start waits queues none beside it. A root's own architect that fails four times at its
// own `implementer:owner` step is started again four times too, and each failure tells the
// controller, the fourth as the first.
//
// The controls: restartFailedOwner with #5162's bound of three queues no start at the fourth
// failure; claimFailed's notice-only branch for a tree's architect queues no restart of the root.
func TestAnOwnerThatFailsAgainAtItsOwnStepIsStartedAgainEachTime(t *testing.T) {
	t.Parallel()
	const failures = 4
	t.Run("a child's own architect", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		child := ownerAtItsStep(t, pool, engine)
		for n := 1; n <= failures; n++ {
			ownerFailed(t, pool, engine, child.Key, n)
			if starts := architectStartsOf(t, pool, child.Key); len(starts) != 1 {
				t.Fatalf("failure %d queued the starts %#v, want one: no count stops the owner's restart", n, starts)
			}
			died := noticesOf(t, pool, child.Key, "worker-died")
			if len(died) != 1 || !strings.Contains(died[0].Reason, "the daemon starts it again now") {
				t.Fatalf("failure %d told the worker-died notices %+v, want one that says the daemon starts it again now", n, died)
			}
			if n == 1 {
				ownerFailed(t, pool, engine, child.Key, 100)
				if again := architectStartsOf(t, pool, child.Key); len(again) != 1 {
					t.Fatalf("a failure while a start waits left %d starts, want the one", len(again))
				}
			}
			dropNotices(t, pool, child.Key)
			if copies := controllerWorkerDied(t, pool, child.Key); copies != 0 {
				t.Fatalf("failure %d gave the controller %d worker-died copies of %s, want none: the architect above stops a failing child's owner", n, copies, child.Key)
			}
			startsRan(t, pool, child.Key)
		}
	})

	t.Run("a root's own architect", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:owner", "reviewer")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		dropNotices(t, pool, root.Key)
		for n := 1; n <= failures; n++ {
			ownerFailed(t, pool, engine, root.Key, n)
			if starts := architectStartsOf(t, pool, root.Key); len(starts) != 1 {
				t.Fatalf("failure %d of the root's owner queued the starts %#v, want one", n, starts)
			}
			if copies := controllerWorkerDied(t, pool, root.Key); copies != n {
				t.Fatalf("after failure %d the controller holds %d worker-died copies of %s, want %d", n, copies, root.Key, n)
			}
			startsRan(t, pool, root.Key)
		}
	})
}

// The operator's retry of a failed owner whose owner-step of the step's run is still queued —
// held for the owner's slot, or for the claim the retry relaunches — queues no second one: the
// queued notice tells the owner when it publishes, and a second would tell the same session the
// same step again. The control is the retry where that notice is gone, which tells the step once
// more (TestAnOwnerStepIsToldToTheOwnerFromEachStartPath's retry subtests).
//
// Before, the retry told the step whatever the outbox held (restart's tellOwner), so the owner
// got the step twice.
func TestTheOperatorsRetryOfAnOwnerWhoseStepIsStillQueuedTellsNothingMore(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	child := childAtOwnersStep(t, pool, engine)
	seedIssuesArchitect(t, pool, child.Key, supervise.StateFailed, "")
	ownerFailed(t, pool, engine, child.Key, 1)
	startsRan(t, pool, child.Key)
	told := ownerSteps(t, pool, child.Key)
	if len(told) != 1 {
		t.Fatalf("the step's start told %+v, want one owner-step still queued", told)
	}

	token := claim.Token(treeRoleToken(t, child.Key, claim.RoleArchitect))
	if result := applyOwned(t, pool, engine, "operator-retry", intake.RestartPhase{Issue: child.Key, Role: claim.RoleArchitect, Claim: token}); result.Refusal != nil {
		t.Fatalf("the operator's retry of the owner = %+v, want it applied", result.Refusal)
	}
	if again := ownerSteps(t, pool, child.Key); len(again) != 1 || again[0].Reason != told[0].Reason {
		t.Fatalf("the retry with the step's owner-step queued holds %+v, want that one alone", again)
	}
}

// An owner-step still queued for another run of the step — an earlier run, which the daemon's
// executor finishes undelivered when the row next runs (ownerStepRuns) — holds back no telling of
// the open run: the operator's retry tells the open run's step once, and so does a launch's
// catch-up. Only an owner-step of the open run itself is the telling that a second would repeat
// (record.Store.OwnerStepPending); an owner-step that names no run holds back nothing.
//
// Before, any owner-step of the issue still queued stopped both (the store's read of a pending
// notice of the kind, NoticePending), so the owner of the open run was told nothing until the
// stale row ran.
func TestAStaleOwnerStepOfAnotherRunHoldsBackNoTellingOfTheOpenRun(t *testing.T) {
	t.Parallel()
	stale := record.Notice{Kind: record.OwnerStepNotice, Role: claim.RoleImplementer, Phase: phase.Implementing,
		Reason: "the earlier run's step", OwnerStep: &record.NoticeStep{Task: "a", Kind: "step", Place: 1, Starts: 0}}
	started := func(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
		t.Helper()
		pool := migratedPool(t)
		engine := returnEngine()
		child := ownerAtItsStep(t, pool, engine)
		factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			return engine.notice(ctx, tx, child.Key, stale)
		})
		return pool, engine, child
	}
	toldOpenRun := func(t *testing.T, pool *pgxpool.Pool, key, by string) {
		t.Helper()
		told := ownerSteps(t, pool, key)
		if len(told) != 2 || told[1].OwnerStep == nil || told[1].OwnerStep.Starts != 1 {
			t.Fatalf("%s with an earlier run's owner-step queued holds %+v, want that one and one owner-step of the open run (starts 1)", by, told)
		}
	}

	t.Run("the operator's retry", func(t *testing.T) {
		pool, engine, child := started(t)
		token := claim.Token(treeRoleToken(t, child.Key, claim.RoleArchitect))
		if result := applyOwned(t, pool, engine, "operator-retry", intake.RestartPhase{Issue: child.Key, Role: claim.RoleArchitect, Claim: token}); result.Refusal != nil {
			t.Fatalf("the operator's retry of the owner = %+v, want it applied", result.Refusal)
		}
		toldOpenRun(t, pool, child.Key, "the retry")
	})

	t.Run("a launch's catch-up", func(t *testing.T) {
		pool, engine, child := started(t)
		claimReady(t, pool, engine, child.Key, claim.RoleArchitect, 2)
		toldOpenRun(t, pool, child.Key, "the launch's ready")
	})
}

// controllerWorkerDied counts the worker-died copies the controller's outbox holds for key.
func controllerWorkerDied(t *testing.T, pool *pgxpool.Pool, key string) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = $1 and issue = $2 and payload->>'kind' = 'worker-died'`,
		string(record.OutboxKindControllerNotice), key).Scan(&rows); err != nil {
		t.Fatalf("count the controller's worker-died copies of %s: %v", key, err)
	}
	return rows
}
