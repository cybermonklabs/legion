package workflow

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// rollForwardWithoutPlan runs the step-record ways back, then models the issue-plan way back's
// loss of key's plan and its step-row stamps at that historical schema boundary. That way back
// also clears task-stopped and children reasons and removes the outbox rows the older release
// cannot read. The real roll forward then supplies the default plan before the next boot.
func rollForwardWithoutPlan(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	rollBackStepRecords(t, pool)
	for _, table := range []string{"plan_steps", "plan_tasks", "issue_plans"} {
		execSQL(t, pool, "delete from "+table+" where issue = $1", key)
	}
	execSQL(t, pool, `update phases set step_task = '', step_place = 0 where issue = $1`, key)
	execSQL(t, pool, `update issues set hold_reason = null where key = $1 and hold_reason in ('task-stopped', 'children')`, key)
	execSQL(t, pool, `delete from outbox where issue = $1 and
		(kind in ('notice', 'controller_notice') and payload->>'kind' in ('task-stopped', 'retro-held', 'plan-not-taken')
			or kind = 'supervise' and payload->>'op' = 'step_stop')`, key)
	rollForwardStepRecords(t, pool)
}

// stepRunsOf is each run of key in step_starts, `<task> <kind> <place> <starts> <run>`, by its place
// and its count.
func stepRunsOf(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select task || ' ' || kind || ' ' || place || ' ' || starts || ' ' || run
		from step_starts where issue = $1 order by task, kind, place, starts`, key)
	if err != nil {
		t.Fatalf("read the runs of %s: %v", key, err)
	}
	defer rows.Close()
	var runs []string
	for rows.Next() {
		var run string
		if err := rows.Scan(&run); err != nil {
			t.Fatalf("read a run of %s: %v", key, err)
		}
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the runs of %s: %v", key, err)
	}
	return runs
}

// A run whose place no step of the walk of its run holds ends at the next settle of its issue,
// stopped, and the daemon logs why. The way back of a rollback dropped the plan rows of task a
// while the implementer ran task a's step 1, so after the roll forward the issue walks today's
// line, where no step is task a's: no start and no end of that line names the place, and the
// settle, which reads every open run of the issue a fact touched, is where it ends. Its end is the
// record its start wrote, ended, under the id of that start, and it names the session and the
// model of the daemon's read of the implementer at that end, as every end of a run does. The runs
// of today's line go on as any run does: the boot opens implementing's, the move to testing ends
// it and starts testing's, which stays open. The control is the same issue with its plan rows
// kept: task a's step 1 ends passed with the move, naming the same read, and nothing is logged.
func TestARunOnNoStepOfItsWalkEndsAtTheNextSettle(t *testing.T) {
	t.Parallel()
	for _, dropped := range []bool{true, false} {
		name := "the plan rows dropped by the way back"
		if !dropped {
			name = "control: the plan rows kept"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			engine, logged := loggedEngine()
			root := stepRoot(t, pool, phase.Admitted)
			implementer := treeRoleToken(t, root.Key, claim.RoleImplementer)
			engine.cfg.StepAgent = func(_ context.Context, _ pgx.Tx, agent claim.Token) StepAgent {
				if string(agent) != implementer {
					return StepAgent{}
				}
				return StepAgent{Session: "s1", Model: "first/first-model"}
			}
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			if dropped {
				rollForwardWithoutPlan(t, pool, root.Key)
			}
			move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})

			taskA := record.StepPlace{Task: "a", Kind: "step", Place: 1}
			var ends []string
			for _, w := range stepWrites(t, pool, root.Key) {
				if w.Task == taskA.Task && w.Kind == taskA.Kind && w.Step == taskA.Place && isEnd(w) {
					if w.ID != StepID(root.Key, 1, taskA, 1) || w.Role != "implementer" || w.Type != "implementation" || w.StartedAt == nil {
						t.Fatalf("the end of task a's step 1 = %+v, want the record its start wrote", w)
					}
					if !w.EndedAt.Equal(stepClock) || w.Session == nil || *w.Session != "s1" || w.Model == nil || *w.Model != "first/first-model" {
						t.Fatalf("the end of task a's step 1 ended at %v with session %v and model %v, want %s, s1 and first/first-model: the read of the implementer at that end",
							w.EndedAt, w.Session, w.Model, stepClock)
					}
					ends = append(ends, resultOf(w))
				}
			}
			wantRuns, wantEnds := []string{"a step 1 1 ended", "default step 2 0 ended", "default step 3 1 open"}, []string{"stopped"}
			if !dropped {
				wantRuns, wantEnds = []string{"a step 1 1 ended", "a step 2 1 open"}, []string{"passed"}
			}
			if runs := stepRunsOf(t, pool, root.Key); !reflect.DeepEqual(runs, wantRuns) {
				t.Fatalf("the runs of %s after the move = %v, want %v", root.Key, runs, wantRuns)
			}
			if !reflect.DeepEqual(ends, wantEnds) {
				t.Fatalf("the ends of task a's step 1 = %v, want %v", ends, wantEnds)
			}
			if said := strings.Contains(logged.String(), offWalkEndedLine); said != dropped ||
				dropped && !strings.Contains(logged.String(), "the plan rows that named its step are gone") {
				t.Fatalf("the log =\n%s\nwant the line %q naming why only where the plan rows are gone", logged.String(), offWalkEndedLine)
			}
		})
	}
}

// A saved terminal start belongs to the stored task, not whichever plan the issue now
// has. The valid-owner arm proves that the same reconcile call can start work.
func TestASavedTerminalStartCannotBorrowTheReplacementPlan(t *testing.T) {
	t.Parallel()
	for _, missing := range []bool{false, true} {
		name := "saved owner still present"
		if missing {
			name = "saved owner absent"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			startDefaultTerminalReview(t, pool, engine, root.Key, true)
			seedMirrorChild(t, pool, heldParentNeverReleased, "backlog", root.Key)
			approveReview(t, pool, engine)
			wait := expectTerminalChildWait(t, pool, engine, root.Key, phase.Retro, heldParentNeverReleased)
			reconcileTerminalChildWait(t, pool, engine, root.Key, false)
			mirrorChild(t, pool, heldParentNeverReleased, root.Key, "done", 2)
			mark := lastOutboxID(t, pool)
			if !missing {
				reconcileTerminalChildWait(t, pool, engine, root.Key, true)
				if starts := phaseStartsOf(supervisesSince(t, pool, root.Key, mark), phase.Retro); len(starts) != 1 || starts[0].Entry == 0 {
					t.Fatalf("the real owner started %+v, want one retro entry", starts)
				}
				return
			}

			// Model the loss of the saved owner's plan rows without rewriting the wait.
			for _, table := range []string{"plan_steps", "plan_tasks", "issue_plans"} {
				execSQL(t, pool, "delete from "+table+" where issue = $1", root.Key)
			}
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
			err := store.TransactScoped(engine.OpenFact(t.Context()), testpg.ForProject(pool), "the test's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
				issue, err := engine.store.Issue(ctx, tx, root.Key)
				if err != nil {
					return err
				}
				if issue == nil || !reflect.DeepEqual(issue.ChildrenWait, &wait) {
					t.Fatalf("premise: replacement did not preserve the native carrier: %+v", issue)
				}
				moved, err := engine.ReconcileChildrenWait(ctx, tx, *issue, nil)
				if moved {
					t.Fatal("reconcile moved the replacement task")
				}
				return err
			})
			if err == nil || !strings.Contains(err.Error(), "holds no such task waiting there") || !strings.Contains(err.Error(), "task default") {
				t.Fatalf("the orphaned wait returned %v, want the missing saved owner named", err)
			}
			if after := issueOf(t, pool, engine, root.Key); !reflect.DeepEqual(after.ChildrenWait, &wait) {
				t.Fatalf("the refusal changed the wait: got %+v, want %+v", after.ChildrenWait, wait)
			}
			if got := supervisesSince(t, pool, root.Key, mark); len(got) != 0 {
				t.Fatalf("the orphaned wait queued %+v, want no start", got)
			}
		})
	}
}
