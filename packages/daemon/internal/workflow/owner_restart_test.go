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

func childAtOwnersStep(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
	t.Helper()
	stepRoot(t, pool, phase.Implementing)
	child := stepChild(t, pool, "LEGION-209", phase.Admitted, nil)
	seedStepsPlan(t, pool, child.Key, child.Generation, "implementer:owner", "reviewer")
	move(t, pool, engine, child.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	return issueOf(t, pool, engine, child.Key)
}
func ownerAtItsStep(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
	t.Helper()
	child := childAtOwnersStep(t, pool, engine)
	if told := ownerSteps(t, pool, child.Key); len(told) != 1 {
		t.Fatalf("initial owner-step = %+v", told)
	}
	dropNotices(t, pool, child.Key)
	seedIssuesArchitect(t, pool, child.Key, supervise.StateFailed, "")
	return child
}
func ownerFailed(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, n int) {
	t.Helper()
	applyOwned(t, pool, engine, fmt.Sprintf("owner-failed-%d", n), intake.ClaimFailed{Issue: key, Role: claim.RoleArchitect, Reason: "launch failures ran out", Cause: supervise.CauseNeverRegistered})
}
func startsRan(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `delete from outbox where kind = 'supervise' and issue = $1 and payload->>'op' = 'start'`, key); err != nil {
		t.Fatal(err)
	}
}
func controllerWorkerDied(t *testing.T, pool *pgxpool.Pool, key string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = $1 and issue = $2 and payload->>'kind' = 'worker-died'`, string(record.OutboxKindControllerNotice), key).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// controllerWorkerDiedReasons is the reason of each worker-died the controller's outbox holds for
// key, oldest first.
func controllerWorkerDiedReasons(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload->>'reason' from outbox where kind = $1 and issue = $2 and payload->>'kind' = 'worker-died' order by id`,
		string(record.OutboxKindControllerNotice), key)
	if err != nil {
		t.Fatal(err)
	}
	reasons, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return reasons
}
func ownerReportsStep1(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	owner := claim.Token(treeRoleToken(t, key, claim.RoleArchitect))
	mustTake(t, "owner implementation", applyFacts(t, pool, engine)("owner-step-1", ownerReportAt(t, pool, engine, key, owner, claim.RoleImplementer, 1, "implement-"+key)))
}

func TestAChildsOwnArchitectThatFailsAtItsOwnStepIsStartedAgainAndToldTheStep(t *testing.T) {
	t.Parallel()
	t.Run("at its own step", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		child := ownerAtItsStep(t, pool, engine)
		ownerFailed(t, pool, engine, child.Key, 1)
		if got, want := architectStartsOf(t, pool, child.Key), []record.SuperviseRequest{plainArchitectStart(child.Generation)}; !reflect.DeepEqual(got, want) {
			t.Fatalf("restart = %+v, want %+v", got, want)
		}
		if died := noticesOf(t, pool, child.Key, "worker-died"); len(died) != 1 || !strings.Contains(died[0].Reason, "LEGION-209's own architect failed at its own step, which only it is told: the daemon starts it again now") ||
			!strings.Contains(died[0].Reason, "stop its task with stop_task") {
			t.Fatalf("failure notices = %+v, want one naming the owner's own step it failed at and how to stop it", died)
		}
		claimReady(t, pool, engine, child.Key, claim.RoleArchitect, 2)
		if told := ownerSteps(t, pool, child.Key); len(told) != 1 || told[0].Role != claim.RoleImplementer {
			t.Fatalf("restarted ready told %+v", told)
		}
	})
	t.Run("control: another worker's step", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		stepRoot(t, pool, phase.Implementing)
		child := stepChild(t, pool, "LEGION-209", phase.Reviewing, nil)
		seedStepsAt(t, pool, child.Key, child.Generation, 2, nil, "implementer:owner", "reviewer")
		seedIssuesArchitect(t, pool, child.Key, supervise.StateFailed, "")
		ownerFailed(t, pool, engine, child.Key, 1)
		if starts := architectStartsOf(t, pool, child.Key); len(starts) != 0 {
			t.Fatalf("worker-step failure restarted owner: %+v", starts)
		}
		if died := noticesOf(t, pool, child.Key, "worker-died"); len(died) != 1 || died[0].Reason == "" || strings.Contains(died[0].Reason, "failed at") {
			t.Fatalf("failure notices = %+v, want one that names no step of the owner's, since none runs", died)
		}
	})
}

func TestAnOwnerThatFailsAgainAtItsOwnStepIsStartedAgainEachTime(t *testing.T) {
	t.Parallel()
	for _, rootOwner := range []bool{false, true} {
		t.Run(fmt.Sprint("root: ", rootOwner), func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			var issue record.Issue
			if rootOwner {
				issue = stepRoot(t, pool, phase.Admitted)
				seedStepsPlan(t, pool, issue.Key, issue.Generation, "implementer:owner", "reviewer")
				move(t, pool, engine, issue.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
				dropNotices(t, pool, issue.Key)
			} else {
				issue = ownerAtItsStep(t, pool, engine)
			}
			for n := 1; n <= 4; n++ {
				ownerFailed(t, pool, engine, issue.Key, n)
				if starts := architectStartsOf(t, pool, issue.Key); len(starts) != 1 {
					t.Fatalf("failure %d queued %+v", n, starts)
				}
				if !rootOwner {
					died := noticesOf(t, pool, issue.Key, "worker-died")
					if len(died) != 1 || !strings.Contains(died[0].Reason, "the daemon starts it again now") || !strings.Contains(died[0].Reason, "failed at its own step") {
						t.Fatalf("failure %d told %+v", n, died)
					}
					if n == 1 {
						ownerFailed(t, pool, engine, issue.Key, 100)
						if starts := architectStartsOf(t, pool, issue.Key); len(starts) != 1 {
							t.Fatalf("pending restart doubled: %+v", starts)
						}
					}
					dropNotices(t, pool, issue.Key)
				}
				wantCopies := 0
				if rootOwner {
					wantCopies = n
				}
				reasons := controllerWorkerDiedReasons(t, pool, issue.Key)
				if copies := controllerWorkerDied(t, pool, issue.Key); copies != wantCopies || len(reasons) != wantCopies {
					t.Fatalf("failure %d controller copies = %d, want %d", n, copies, wantCopies)
				}
				for _, reason := range reasons {
					if !strings.Contains(reason, "It is the owner of LEGION-208's step at its own step, which only it is told") || !strings.Contains(reason, "ask whether to park LEGION-208") {
						t.Fatalf("failure %d told the controller %q, want it to name the owner's own step and how to stop it", n, reason)
					}
				}
				startsRan(t, pool, issue.Key)
			}
		})
	}
}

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
		t.Fatalf("initial queued owner notice = %+v", told)
	}
	token := claim.Token(treeRoleToken(t, child.Key, claim.RoleArchitect))
	mustTake(t, "operator retry", applyOwned(t, pool, engine, "operator-retry", intake.RestartPhase{Issue: child.Key, Role: claim.RoleArchitect, Claim: token}))
	if again := ownerSteps(t, pool, child.Key); len(again) != 1 || again[0].Reason != told[0].Reason {
		t.Fatalf("retry doubled notice: %+v", again)
	}
}

func TestAStaleOwnerStepOfAnotherRunHoldsBackNoTellingOfTheOpenRun(t *testing.T) {
	t.Parallel()
	for _, retry := range []bool{false, true} {
		t.Run(fmt.Sprint("operator retry: ", retry), func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			child := ownerAtItsStep(t, pool, engine)
			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return engine.notice(ctx, tx, child.Key, record.Notice{Kind: record.OwnerStepNotice, Role: claim.RoleImplementer, Phase: phase.Implementing, Reason: "earlier run", OwnerStep: &record.NoticeStep{Task: "a", Kind: record.PlaceStep, Place: 1, Starts: 0}})
			})
			if retry {
				token := claim.Token(treeRoleToken(t, child.Key, claim.RoleArchitect))
				mustTake(t, "operator retry", applyOwned(t, pool, engine, "operator-retry", intake.RestartPhase{Issue: child.Key, Role: claim.RoleArchitect, Claim: token}))
			} else {
				claimReady(t, pool, engine, child.Key, claim.RoleArchitect, 2)
			}
			told := ownerSteps(t, pool, child.Key)
			if len(told) != 2 || told[1].OwnerStep == nil || told[1].OwnerStep.Starts != 1 {
				t.Fatalf("stale notice suppressed current run: %+v", told)
			}
		})
	}
}
