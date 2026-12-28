package workflow

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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
			var endedAt *time.Time
			if err := pool.QueryRow(t.Context(), `select ended_at from step_starts where issue = $1 and task = 'a' and kind = 'step' and place = 1 and starts = 1`,
				root.Key).Scan(&endedAt); err != nil {
				t.Fatalf("read the end of task a's step 1: %v", err)
			}
			if endedAt == nil || !endedAt.Equal(stepClock) {
				t.Fatalf("the run of task a's step 1 stores its end at %v, want %s", endedAt, stepClock)
			}
			if said := strings.Contains(logged.String(), offWalkEndedLine); said != dropped ||
				dropped && !strings.Contains(logged.String(), "the plan rows that named its step are gone") {
				t.Fatalf("the log =\n%s\nwant the line %q naming why only where the plan rows are gone", logged.String(), offWalkEndedLine)
			}
		})
	}
}
