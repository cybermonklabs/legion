package workflow

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAPlanWaitingAtGenerationZeroKeepsEarlierTaskWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                 string
		later, adopting      bool
		formerOwner          bool
		branchOnly, pullOnly bool
	}{
		{name: "first version before re-entry"},
		{name: "later version before re-entry", later: true},
		{name: "first version before adoption", adopting: true},
		{name: "later version before adoption", later: true, adopting: true},
		{name: "first version before adoption of a former owner's plan", adopting: true, formerOwner: true},
		{name: "first version before adoption with only a branch", adopting: true, formerOwner: true, branchOnly: true},
		{name: "later version before re-entry with only a branch", later: true, branchOnly: true},
		{name: "first version before adoption with only a pull request", adopting: true, formerOwner: true, pullOnly: true},
		{name: "later version before re-entry with only a pull request", later: true, pullOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), returnEngine()
			root := stepRoot(t, pool, phase.Implementing)
			child := stepChild(t, pool, "LEGION-209", phase.Admitted, nil)
			b := planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskWaiting}
			if tc.pullOnly {
				// A legacy task could hold the issue's branch without a branch on its row.
				b.state, b.place = record.TaskStopped, stepPlace(1)
			}
			tasks := []planTask{b}
			if !tc.pullOnly {
				tasks = append(tasks, planTask{id: "z", steps: []string{"reviewer:z"}, agents: []claim.Agent{"rev-z"}, needs: []string{"b"}, state: record.TaskWaiting})
			}
			seedTasks(t, pool, child.Key, child.Generation, tasks...)
			branch := plan.TaskBranch(child.Key, "b")
			if tc.pullOnly {
				branch = claim.IssueBranch(child.Key)
			} else {
				seedTaskBranch(t, pool, child.Key, "b", branch)
			}
			if !tc.branchOnly && !tc.pullOnly {
				seedRun(t, pool, child.Key, child.Generation, "b", 1, claim.Token(treeRoleToken(t, child.Key, claim.RoleImplementer)), false)
			}
			if !tc.branchOnly {
				seedPR(t, pool, record.PullRequest{Issue: child.Key, Repo: child.Repo, Number: 43, Branch: branch, Base: "main", HeadSHA: "head-b", State: record.PullRequestOpen})
			}
			execSQL(t, pool, `update issues set issue_state = 'done', phase = 'done', status = 'backlog' where key = $1`, child.Key)
			var adopting string
			if tc.adopting {
				const parked = "LEGION-210"
				seedIssue(t, pool, record.Issue{Key: parked, Tree: parked, Project: root.Project,
					Repo: root.Repo, DefaultBranch: root.DefaultBranch, GitHubRepo: root.GitHubRepo,
					Generation: 1, OwnState: record.IssueDone, Phase: phase.Done, Status: "backlog"})
				execSQL(t, pool, `update issues set tree = $2 where key = $1`, child.Key, parked)
				adopting = root.Key
				giver := root.Key
				if tc.formerOwner {
					giver = parked
				}
				execSQL(t, pool, `update issue_plans set given_by = $2 where issue = $1`,
					child.Key, string(treeRoleToken(t, giver, claim.RoleArchitect)))
			}

			apply := applyFacts(t, pool, engine)
			if tc.later {
				keep := ownersPlan(t, child.Key, 0, 1, keyed(t, "b", "", []string{"implementer:b"}), keyed(t, "z", "", []string{"reviewer:z"}, "b"))
				keep.Adopting = adopting
				mustTake(t, "the plan that keeps b", apply("keep-pending-b", keep))
			}
			remove := ownersPlan(t, child.Key, 0, 2, keyed(t, "z", "", []string{"implementer:z"}))
			remove.Adopting = adopting
			result := apply("remove-pending-b", remove)
			want := "pull request #43"
			if tc.branchOnly {
				want = branch
			}
			if result.Refusal == nil || result.Refusal.Code != "PLAN_REFUSED" || len(result.Refusal.Reasons) != 1 ||
				result.Refusal.Reasons[0].Task != "b" || !strings.Contains(result.Refusal.Reasons[0].Reason, want) {
				t.Fatalf("remove b from the parked child's plan: got %+v, want PLAN_REFUSED naming b and %s", result.Refusal, want)
			}
		})
	}
}

func TestAPlanWaitingAtGenerationZeroCannotOmitWorkAbsentFromTheOlderPendingPlan(t *testing.T) {
	t.Parallel()
	t.Run("later version", func(t *testing.T) { stalePendingPlan(t, false) })
	t.Run("same version given by another owner", func(t *testing.T) { stalePendingPlan(t, true) })
}

func stalePendingPlan(t *testing.T, anotherGiver bool) {
	t.Helper()
	pool, engine := migratedPool(t), returnEngine()
	stepRoot(t, pool, phase.Implementing)
	child := stepChild(t, pool, "LEGION-209", phase.Admitted, nil)
	apply := applyFacts(t, pool, engine)
	mustTake(t, "plan before the first run", apply("pending-v1",
		ownersPlan(t, child.Key, 0, 1, keyed(t, "z", "", []string{"implementer:z", "tester:z"}))))
	mustTake(t, "plan that the first run uses", apply("selected-v2",
		ownersPlan(t, child.Key, child.Generation, 2, keyed(t, "b", "", []string{"implementer:b"}), keyed(t, "z", "", []string{"reviewer:z"}, "b"))))
	branch := plan.TaskBranch(child.Key, "b")
	seedTaskBranch(t, pool, child.Key, "b", branch)
	seedRun(t, pool, child.Key, child.Generation, "b", 1, claim.Token(treeRoleToken(t, child.Key, claim.RoleImplementer)), false)
	seedPR(t, pool, record.PullRequest{Issue: child.Key, Repo: child.Repo, Number: 43, Branch: branch, Base: "main", HeadSHA: "head-b", State: record.PullRequestOpen})
	execSQL(t, pool, `update issues set issue_state = 'done', phase = 'done', status = 'backlog' where key = $1`, child.Key)
	before := planStandingOf(t, pool, engine, child.Key, 0).plan

	remove := ownersPlan(t, child.Key, 0, 3, keyed(t, "z", "", []string{"implementer:z", "tester:z"}))
	if anotherGiver {
		engine.cfg.Clock = func() time.Time { return stepClock.Add(time.Hour) }
		remove.Plan.Version = 1
		remove.GivenBy = claim.Token(treeRoleToken(t, child.Key, claim.RoleArchitect))
	}
	got := apply("pending-v3", remove).Refusal
	if got == nil || got.Code != "PLAN_REFUSED" || len(got.Reasons) != 1 || got.Reasons[0].Task != "b" ||
		!strings.Contains(got.Reasons[0].Reason, "pull request #43") {
		t.Fatalf("the pending give dropped b's live-generation work: got %+v, want a refusal naming b and pull request #43", got)
	}
	if after := planStandingOf(t, pool, engine, child.Key, 0).plan; !reflect.DeepEqual(before, after) {
		t.Fatalf("the refusal changed the pending plan: before %+v; after %+v", before, after)
	}
}

func TestFirstStepKeepsAnEarlierOwnersPlanThatHasWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		lostRole, orphan bool
		want             record.TaskState
	}{
		{name: "walks the retained plan", want: record.TaskRunning},
		{name: "an orphan readmitted as a root keeps its plan", orphan: true, want: record.TaskRunning},
		{name: "holds the retained plan if its role's model is not listed", lostRole: true, want: record.TaskStopped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), returnEngine()
			root := stepRoot(t, pool, phase.Implementing)
			child := stepChild(t, pool, "LEGION-209", phase.Admitted, nil)
			const parked = "LEGION-210"
			seedIssue(t, pool, record.Issue{Key: parked, Tree: parked, Project: root.Project,
				Repo: root.Repo, DefaultBranch: root.DefaultBranch, GitHubRepo: root.GitHubRepo,
				Generation: 1, OwnState: record.IssueDone, Phase: phase.Done, Status: "backlog"})
			seedTasks(t, pool, child.Key, child.Generation,
				planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskWaiting})
			branch := plan.TaskBranch(child.Key, "b")
			seedTaskBranch(t, pool, child.Key, "b", branch)
			seedPR(t, pool, record.PullRequest{Issue: child.Key, Repo: child.Repo, Number: 43, Branch: branch, Base: "main", HeadSHA: "head-b", State: record.PullRequestOpen})
			execSQL(t, pool, `update issue_plans set given_by = $2 where issue = $1`,
				child.Key, string(treeRoleToken(t, parked, claim.RoleArchitect)))
			if tc.lostRole {
				// The retained plan's step names builder, a role that plan defines on the model m-b,
				// which this deployment does not list (returnEngine lists none), so the walk stops
				// the task at it (lostWork) rather than start an agent.
				execSQL(t, pool, `update plan_steps set role = 'builder' where issue = $1`, child.Key)
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().PutPlanRoles(t.Context(), tx, child.Key, child.Generation, 1, []record.PlanRole{
						{Issue: child.Key, Generation: child.Generation, Role: "builder", PlanVersion: 1, Type: plan.TypeImplementation, Model: "m-b"}})
				})
			}
			next := child.Generation + 1
			execSQL(t, pool, `update issues set generation = $2 where key = $1`, child.Key, int64(next))
			if tc.orphan {
				execSQL(t, pool, `update issues set tree = key, parent = null, handed_over = true where key = $1`, child.Key)
				seedTreeLifecycle(t, pool, child.Key)
			}

			firstStep(t, pool, engine, child.Key)

			current := planStandingOf(t, pool, engine, child.Key, next).plan
			task, present := current.TaskOf("b")
			if !present || current.Version.Version != 1 || task.State != tc.want {
				t.Fatalf("the adopted child's selected plan = %+v; want former version 1 with task b %s", current, tc.want)
			}
			previous := planStandingOf(t, pool, engine, child.Key, child.Generation).plan
			held, present := previous.TaskOf("b")
			if !present || held.Branch != branch {
				t.Fatalf("the earlier plan = %+v; want b's work on %s retained", previous, branch)
			}
			var told bool
			for _, notice := range noticesOf(t, pool, child.Key, "plan-not-taken") {
				told = told || strings.Contains(notice.Reason, "task b has implementation work") &&
					strings.Contains(notice.Reason, branch) && strings.Contains(notice.Reason, "pull request #43")
			}
			if !told {
				t.Fatalf("owner was not told why the first step kept b's work")
			}
		})
	}
}
