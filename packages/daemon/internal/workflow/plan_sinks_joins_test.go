package workflow

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestRepairOfHeldPlanStartsOnlyTheMissingJoinedMember(t *testing.T) {
	t.Parallel()
	for _, joined := range []bool{false, true} {
		name := "serial control"
		if joined {
			name = "joined reviewer"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Testing)
			steps := []string{"tester", "reviewer"}
			versionSteps := steps
			if joined {
				steps[1] = plan.JoinMark + steps[1]
				versionSteps = []string{"tester+reviewer"}
			}
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: steps, agents: []claim.Agent{"tester", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone, place: stepPlace(1)})
			seedTaskPRs(t, pool, root.Key, "a", "b")
			seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1},
				agentClaim(t, root.Key, "tester"), record.RunEntry{Entry: 1, Task: "test a"}, stepClock, true)
			apply := applyFacts(t, pool, engine)
			rebooted(t, pool)
			joinFactSpent(t, "the boot", apply("boot", intake.DaemonBooted{Boot: 1}))
			if issue := issueOf(t, pool, engine, root.Key); issue.Hold == nil || issue.Hold.Reason != record.HoldPlanSinks {
				t.Fatalf("before repair the issue stands %s with hold %+v, want held for unrecorded needs", issue.Phase, issue.Hold)
			}
			if !slices.ContainsFunc(openRunsNow(t, pool, root.Key), func(run record.Run) bool {
				return run.Ref.Generation() == root.Generation &&
					run.Ref.Place() == (record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1})
			}) {
				t.Fatal("the tester's existing run did not survive the hold")
			}
			if reviewers := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(reviewers) != 0 {
				t.Fatalf("reviewer starts while held: %+v, want none", reviewers)
			}
			before := len(roleStartsOf(t, pool, root.Key, claim.RoleTester))
			mustTake(t, "version that repairs the hold", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
				keyed(t, "a", "", versionSteps), keyed(t, "b", "", []string{"implementer"}),
				keyed(t, "c", "", []string{"implementer", "tester"}, "a", "b"))))
			if issue := issueOf(t, pool, engine, root.Key); issue.Hold != nil {
				t.Fatalf("plan repair left its hold: %+v", issue.Hold)
			}
			if after := len(roleStartsOf(t, pool, root.Key, claim.RoleTester)); after != before {
				t.Fatalf("the open tester was restarted: %d starts before repair, %d after", before, after)
			}
			want := 0
			if joined {
				want = 1
			}
			reviewers := roleStartsOf(t, pool, root.Key, claim.RoleReviewer)
			if len(reviewers) != want {
				t.Fatalf("reviewer starts after repair = %+v, want %d", reviewers, want)
			}
			if joined {
				assertStartOf(t, reviewers[0], "a")
			}
		})
	}
}

func TestAJoinedReviewIsKeptWhileItsPlanNeedsAreUnrecorded(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{true, false} {
		name := "control: needs recorded"
		var needs []string
		if held {
			name = "needs unrecorded"
		} else {
			needs = []string{"a"}
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Testing)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"tester", plan.JoinMark + "reviewer"}, agents: []claim.Agent{"tester", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: needs, state: record.TaskWaiting})
			seedTaskPRs(t, pool, root.Key, "a")
			onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				if got := record.HeldFor(s.issue, record.HoldPlanSinks); got != held {
					t.Fatalf("the plan-needs hold is %t, want %t: %+v", got, held, s.issue.Hold)
				}
				pr, err := engine.scopePullRequestRow(ctx, tx, s)
				if err != nil || pr == nil {
					t.Fatalf("the joined task's pull request is %+v: %v", pr, err)
				}
				return engine.reportJoinedBy(ctx, tx, s, 2, pr, "GitHub review")
			})
			if held {
				a := tasksOf(t, pool, engine, root.Key)["a"]
				if a.Place != stepPlace(1) || !slices.Contains(a.JoinReported, 2) {
					t.Fatalf("held joined review ended at %+v, reports %v; want the tester place and the review preserved", a.Place, a.JoinReported)
				}
			}
		})
	}
}
