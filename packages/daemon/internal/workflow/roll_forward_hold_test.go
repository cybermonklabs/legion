package workflow

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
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

// After the way back clears a parent's children hold and drops the plan, a roll forward gives
// it the default plan with a plain hold. The last child can leave, but cannot start the retro.
// The control keeps the plan and the children wait.
func TestAHoldWhosePlanRowsTheWayBackDroppedIsAPlainHold(t *testing.T) {
	t.Parallel()
	for _, dropped := range []bool{false, true} {
		suffix := ": control, rows kept"
		if dropped {
			suffix = ": rows dropped by the way back"
		}
		t.Run("the last child's leave of a parent held for its children"+suffix, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
			stepChild(t, pool, heldParentChild, phase.Implementing, nil)
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			walksTodaysLine(t, pool, root.Key, root.Generation)
			move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			approveReview(t, pool, engine)
			if held := issueOf(t, pool, engine, root.Key); !record.HeldForChildren(held) {
				t.Fatalf("premise: %s stands in %s hold %+v, want held for children", root.Key, held.Phase, held.Hold)
			}
			if dropped {
				rollForwardWithoutPlan(t, pool, root.Key)
			}
			done := intake.DispatchIssue{Key: heldParentChild, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated", Status: "done",
				Title: heldParentChild, Parent: "LEGION-208", Rank: "V"}
			if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "dispatch", "child-done", done, engine, admissionStub{}); err != nil {
				t.Fatalf("the last child's done fails its fact: %v", err)
			}
			parent := issueOf(t, pool, engine, root.Key)
			if !dropped {
				if parent.Phase != phase.Retro {
					t.Fatalf("%s stands in %s after its last child left, want its retro started", root.Key, parent.Phase)
				}
				return
			}
			if parent.Phase != phase.Held {
				t.Fatalf("%s stands in %s after its last child left, want it still held: a plain hold starts no retro", root.Key, parent.Phase)
			}
		})
	}
}

// An older issue held from merging by a failed merger receives the default plan at the upgrade
// (rollForwardWithoutPlan). Its merge takes it into verifying, as the merge of a task that merges
// does: a hold from merging awaits that merge (awaitsMerge), so the hold goes and the architect is
// told no merge outside merging (no pr-merged notice).
func TestAnUpgradedIssueHeldFromMergingTakesItsMergeIntoVerifying(t *testing.T) {
	t.Parallel()
	engine := returnEngine()
	pool := migratedPool(t)
	held := stepRoot(t, pool, phase.Held)
	held.Hold = &record.Hold{From: phase.Merging}
	seedAt(t, pool, held, phase.Held)
	rollForwardWithoutPlan(t, pool, held.Key)

	if result := applyFacts(t, pool, engine)("merged", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42"}); result.Refusal != nil {
		t.Fatalf("the merge of the upgraded issue's default task was refused: %+v", result.Refusal)
	}
	if issue := issueOf(t, pool, engine, held.Key); issue.Phase != phase.Verifying || issue.Hold != nil {
		t.Fatalf("%s on the upgraded default plan stands in %s (hold %+v) after its merge, want verifying", held.Key, issue.Phase, issue.Hold)
	}
	if notices := noticesOf(t, pool, held.Key, "pr-merged"); len(notices) != 0 {
		t.Fatalf("the pr-merged notices = %+v, want none: the merge was taken from the hold from merging", notices)
	}
}

// An older issue receives the default plan at the upgrade (rollForwardWithoutPlan), and its task
// leaves the workflow with it: a person's move of the root out of the workflow leaves the task
// default left, and the root done and lingering.
func TestAnUpgradedIssuesDefaultTaskLeavesWithIt(t *testing.T) {
	t.Parallel()
	engine := returnEngine()
	pool := migratedPool(t)
	bare := stepRoot(t, pool, phase.Implementing)
	seedAt(t, pool, bare, phase.Implementing)
	rollForwardWithoutPlan(t, pool, bare.Key)

	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, bare.Key)
		if err != nil {
			return err
		}
		return engine.leave(ctx, tx, *issue, "icebox", "a test")
	})
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := engine.store.Plan(ctx, tx, bare.Key, bare.Generation)
		if err == nil && (stored == nil || len(stored.Tasks) != 1 || stored.Tasks[0].Task != "default" || stored.Tasks[0].State != record.TaskLeft) {
			t.Errorf("the upgraded issue has the plan %+v after it left, want its default task left", stored)
		}
		return err
	})
	if issue := issueOf(t, pool, engine, bare.Key); issue.Phase != phase.Done || issue.LingerUntil == nil {
		t.Fatalf("%s on the upgraded default plan stands in %s (linger %v) after it left, want done and lingering", bare.Key, issue.Phase, issue.LingerUntil)
	}
}
