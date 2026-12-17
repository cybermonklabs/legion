package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The sweep judges each open run of an idle architect's acceptance on its own: task a's
// acceptance run, silent past the bound, mints the owner's silence although task b's tester run
// started later and within the bound. The control is the same sweep with b's run never started.
func TestTheSweepMintsAnOwnersSilenceOverEachOpenAcceptanceBesideABusySibling(t *testing.T) {
	t.Parallel()
	const key = "LEGION-1"
	start := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	for _, sibling := range []bool{true, false} {
		name := "beside a newer run of task b"
		if !sibling {
			name = "with no other run"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			architect := mustClaimToken(t, key, claim.RoleArchitect)
			// run starts a run of task's step at place under token at at, as the store keeps it.
			run := func(tx pgx.Tx, stored *record.StoredPlan, task string, place int, token claim.Token, at time.Time) record.Run {
				t.Helper()
				row, found := stored.TaskOf(task)
				if !found {
					t.Fatalf("the plan of %s holds no task %s", key, task)
				}
				started, err := records.StartRun(context.Background(), tx, row.ID, record.TaskPlace{Kind: record.PlaceStep, Position: place},
					record.RunStart{Claim: token, StartedAt: at, Record: func(record.StepRef) record.StepRecord {
						return record.StepRecord{Task: task, Step: place, Kind: record.PlaceStep, Generation: 1}
					}})
				if err != nil {
					t.Fatalf("start the run of %s's task %s at step %d: %v", key, task, place, err)
				}
				return started
			}
			var acceptance record.Run
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				var steps []record.PlanStep
				var tasks []record.PlanTask
				for _, task := range []string{"a", "b"} {
					tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: task, BlockText: "Do " + task + ".", StepsByDefault: true,
						State: record.TaskRunning})
					for _, step := range record.TodaysSteps {
						step.Issue, step.Generation, step.Task = key, 1, task
						steps = append(steps, step)
					}
				}
				if err := records.PutPlan(ctx, tx, record.PlanVersion{Issue: key, Generation: 1, Source: record.PlanSourceDefault, GivenAt: start},
					tasks, record.NameAgents(nil, nil, nil, steps)); err != nil {
					return err
				}
				stored, err := records.Plan(ctx, tx, key, 1)
				if err != nil {
					return err
				}
				acceptance = run(tx, stored, "a", 5, architect, start)
				if sibling {
					run(tx, stored, "b", 3, mustClaimToken(t, key, claim.RoleTester), start.Add(ownerBound+ownerBound/2))
				}
				return nil
			}); err != nil {
				t.Fatalf("seed the runs of %s: %v", key, err)
			}
			if acceptance.Role != claim.RoleArchitect {
				t.Fatalf("premise: task a's acceptance run is the role %q's, want the architect's", acceptance.Role)
			}
			owner := supervise.Claim{Token: architect, Issue: key, Role: claim.RoleArchitect, Generation: 4, State: supervise.StateIdle,
				Step: supervise.StepRecord{At: start.Add(-time.Hour)}}
			clock := &heldClock{at: start.Add(2 * ownerBound)}
			var minted []sweptFact
			s := &supervision{cfg: config.Config{WorkerSilence: ownerBound, WorkerBackground: 4 * time.Hour}, log: quietLogger(),
				plan: plan{clock: clock}, supervisor: &supervisor{store: outboxTreeStore(t, pool)},
				applySweepFacts: func(_ context.Context, facts []sweptFact) (map[string]bool, error) {
					minted = append(minted, facts...)
					return nil, nil
				},
				openRuns: (&workflowRuntime{pool: pool, records: records}).openRuns,
			}
			s.tellSilentPhaseWorkers(context.Background(), []supervise.Claim{owner})
			want := ownerSilentEventID(architect, owner.Generation, start, acceptance)
			if !slices.ContainsFunc(minted, func(fact sweptFact) bool {
				silent, ok := fact.Fact.(intake.WorkerSilent)
				return ok && silent.Role == claim.RoleArchitect && fact.ID == want
			}) {
				t.Fatalf("the sweep past the bound of task a's acceptance minted %+v, want the owner's silence keyed on that run, %s", minted, want)
			}
		})
	}
}
