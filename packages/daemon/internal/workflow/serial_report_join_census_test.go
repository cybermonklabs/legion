package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestSerialReportsAndTaskJoinsNeverTakeAMemberReport(t *testing.T) {
	t.Parallel()
	for _, decision := range []string{"approved", "changes_requested"} {
		t.Run(decision, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"tester", "reviewer", "acceptance:owner"}, agents: []claim.Agent{"test-c", "rev-c", "owner"}, needs: []string{"a"}, state: record.TaskWaiting},
				planTask{id: "z", steps: []string{"tester"}, agents: []claim.Agent{"test-z"}, needs: []string{"c"}, state: record.TaskWaiting})
			key := f.issue.Key
			checkCore := func(s coreworkflow.State) error {
				if len(s.Tasks) != 3 {
					return fmt.Errorf("want the three serial tasks, got %+v", s.Tasks)
				}
				for _, task := range s.Tasks {
					for _, step := range task.Line {
						if step.Together {
							return fmt.Errorf("fixture changed: task %s is not serial", task.ID)
						}
					}
					if len(task.GroupTaken) != 0 || task.GroupReturnTo != 0 {
						return fmt.Errorf("serial task %s loaded taken member reports %v, return to %d", task.ID, task.GroupTaken, task.GroupReturnTo)
					}
				}
				return nil
			}
			checkpoint := func(where string) map[string]record.PlanTask {
				t.Helper()
				tasks := tasksOf(t, f.pool, f.engine, key)
				for id, task := range tasks {
					if len(task.JoinReported) != 0 || task.JoinReturnTo != 0 {
						t.Fatalf("%s: serial task %s persisted taken member reports %v, return to %d", where, id, task.JoinReported, task.JoinReturnTo)
					}
				}
				if err := checkCore(committedCoreState(t, f.pool, f.engine, key)); err != nil {
					t.Fatalf("%s: %v", where, err)
				}
				return tasks
			}
			adapter := workflowcore.New(adapterStore(f.engine), f.engine)
			runner := workflowcore.Runner(corePool(f.pool), adapter).WithClock(f.engine)
			f.engine.coreEvents = workflowcore.NewEvents(observedJoinPromotion{EventsRunner: runner, check: func(ctx context.Context, tx pgx.Tx, issue string, e coreworkflow.Event, before bool) error {
				if issue != key {
					return nil
				}
				s, err := loadCoreState(ctx, tx, f.engine, key)
				if err != nil {
					return err
				}
				if err := checkCore(s); err != nil {
					return fmt.Errorf("%s before=%t: %w", e.Kind, before, err)
				}
				return nil
			}}, adapter)

			checkpoint("initial plan")
			deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
			mustTake(t, "A's first report", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-first"))
			assertWaits(t, checkpoint("first report queues the join"), "c", stepPlace(1), record.StepWaitJoin)
			joinEnds(t, f.pool, f.engine, key, "c")
			assertWaits(t, checkpoint("TaskJoined starts C"), "c", stepPlace(1), record.StepWaitNone)

			deliverStart(t, f.pool, key, "c", claim.RoleTester)
			mustTake(t, "C's tester passes", f.complete("c", claim.RoleTester, "test-c", "pass", "c-test"))
			assertWaits(t, checkpoint("tester report"), "c", stepPlace(2), record.StepWaitNone)
			deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
			mustTake(t, "C's reviewer reports", f.complete("c", claim.RoleReviewer, "rev-c", "", "c-review"))
			assertWaits(t, checkpoint("reviewer report before decision"), "c", stepPlace(2), record.StepWaitNone)

			pr := f.pulls["c"]
			mustTake(t, "maintainer's decision", applyFactsRaw(t, f.pool, f.engine)("c-decision", intake.PullRequestReview{
				Repo: pr.Repo, Number: pr.Number, ID: 1, State: decision, CommitID: pr.HeadSHA, HeadSHA: pr.HeadSHA,
				Author: "maintainer", AuthorCanWrite: true, Body: "Reviewed A's input.", SubmittedAt: stepClock,
			}))
			if decision == "changes_requested" {
				tasks := checkpoint("maintainer returns A and holds C")
				assertWaits(t, tasks, "c", stepPlace(2), record.StepWaitAttestation)
				assertWaits(t, tasks, "a", stepPlace(1), record.StepWaitNone)
				deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
				mustTake(t, "A's repaired report", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-second"))
				waiting := checkpoint("repaired input queues a rejoin")
				assertWaits(t, waiting, "c", stepPlace(1), record.StepWaitJoin)
				joinEnds(t, f.pool, f.engine, key, "c")
				assertWaits(t, checkpoint("TaskJoined starts the rejoined serial tester"), "c", stepPlace(1), record.StepWaitNone)
				return
			}
			assertWaits(t, checkpoint("maintainer approves the reported review"), "c", stepPlace(3), record.StepWaitNone)
			by, generation, entry := treeArchitectsRead(t, f.pool, f.engine, key)
			result, err := factAnswered(t, f.pool, f.engine, "sign-off-c", intake.SignOff{Issue: key, By: by, Generation: generation, Entry: entry, Task: "c"})
			if err != nil {
				t.Fatal(err)
			}
			mustTake(t, "owner's serial acceptance", result)
			if c := checkpoint("owner accepts C")["c"]; c.State != record.TaskPassed {
				t.Fatalf("owner's acceptance did not pass C: %+v", c)
			}
		})
	}
}
