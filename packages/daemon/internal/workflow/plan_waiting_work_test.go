package workflow

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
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
			tasks := []planTask{b}
			if !tc.pullOnly {
				tasks = append(tasks, planTask{id: "z", steps: []string{"reviewer:z"}, agents: []claim.Agent{"rev-z"}, needs: []string{"b"}, state: record.TaskWaiting})
			}
			seedTasks(t, pool, child.Key, child.Generation, tasks...)
			branch := claim.IssueBranch(child.Key)
			if !tc.pullOnly {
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
	branch := claim.IssueBranch(child.Key)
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
		name                           string
		lostRole, orphan, designReport bool
		want                           record.TaskState
	}{
		{name: "walks the retained plan", want: record.TaskRunning},
		{name: "the design report settles the retained plan", designReport: true, want: record.TaskRunning},
		{name: "an orphan readmitted as a root keeps its plan", orphan: true, want: record.TaskRunning},
		{name: "holds the retained plan if its role is missing", lostRole: true, want: record.TaskStopped},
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
			branch := claim.IssueBranch(child.Key)
			seedTaskBranch(t, pool, child.Key, "b", branch)
			seedPR(t, pool, record.PullRequest{Issue: child.Key, Repo: child.Repo, Number: 43, Branch: branch, Base: "main", HeadSHA: "head-b", State: record.PullRequestOpen})
			execSQL(t, pool, `update issue_plans set given_by = $2 where issue = $1`,
				child.Key, string(treeRoleToken(t, parked, claim.RoleArchitect)))
			if tc.lostRole {
				execSQL(t, pool, `update plan_steps set role = 'former-builder' where issue = $1`, child.Key)
			}
			next := child.Generation + 1
			execSQL(t, pool, `update issues set generation = $2 where key = $1`, child.Key, int64(next))
			if tc.orphan {
				execSQL(t, pool, `update issues set tree = key, parent = null, handed_over = true where key = $1`, child.Key)
				seedTreeLifecycle(t, pool, child.Key)
			}

			if tc.designReport {
				giveDesign(t, applyFacts(t, pool, engine), child.Key, next)
				if got := noticesOf(t, pool, child.Key, "plan-not-taken"); len(got) != 1 {
					t.Fatalf("plan-not-taken notices after the design report = %d %+v, want one", len(got), got)
				}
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
			notices := noticesOf(t, pool, child.Key, "plan-not-taken")
			if len(notices) != 1 || !strings.Contains(notices[0].Reason, "task b has implementation work") ||
				!strings.Contains(notices[0].Reason, branch) || !strings.Contains(notices[0].Reason, "pull request #43") {
				t.Fatalf("plan-not-taken notices after promotion = %d %+v, want one explaining why it kept b's work", len(notices), notices)
			}
		})
	}
}

// stoppedBeforeReportRoot is the root LEGION-208 at admitted with no work-start receipt, whose plan
// of generation 1 an earlier owner (LEGION-210's architect) gave and whose task b holds a branch,
// moved on to generation 2, so its first plan keeps that earlier plan for b's work.
func stoppedBeforeReportRoot(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue, uint64) {
	t.Helper()
	pool, engine := migratedPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	const parked = "LEGION-210"
	seedIssue(t, pool, record.Issue{Key: parked, Tree: parked, Project: root.Project,
		Repo: root.Repo, DefaultBranch: root.DefaultBranch, GitHubRepo: root.GitHubRepo,
		Generation: 1, OwnState: record.IssueDone, Phase: phase.Done, Status: "backlog"})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "b", claim.IssueBranch(root.Key))
	execSQL(t, pool, `update issue_plans set given_by = $2 where issue = $1`,
		root.Key, string(treeRoleToken(t, parked, claim.RoleArchitect)))
	next := root.Generation + 1
	execSQL(t, pool, `update issues set generation = $2 where key = $1`, root.Key, int64(next))
	return pool, engine, root, next
}

// keptOnceAndStarted fails unless the issue's architect was told of the kept plan once and the
// promotion runs the kept task b.
func keptOnceAndStarted(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, generation uint64, afterStop int) {
	t.Helper()
	if got := noticesOf(t, pool, key, "plan-not-taken"); afterStop != 1 || len(got) != 1 {
		t.Fatalf("plan-not-taken notices: %d after the stop, %d in all %+v; want one", afterStop, len(got), got)
	}
	current := planStandingOf(t, pool, engine, key, generation).plan
	if task, present := current.TaskOf("b"); !present || task.State != record.TaskRunning {
		t.Fatalf("the plan the promotion walks = %+v, want the kept task b running", current)
	}
}

// stop_task before the design report settles the first plan (taskStopped), a person's todo ends the
// stop at the same generation (waitForFirstStep), and the design report and the promotion find the
// generation settled.
func TestAStopBeforeTheDesignReportSettlesTheFirstPlanOnce(t *testing.T) {
	t.Parallel()
	pool, engine, root, next := stoppedBeforeReportRoot(t)
	apply := applyFacts(t, pool, engine)
	if result := apply("stop-b", ownersStop(t, issueOf(t, pool, engine, root.Key), "b")); result.Refusal != nil {
		t.Fatalf("the owner's stop of b = %+v, want it taken", result.Refusal)
	}
	afterStop := len(noticesOf(t, pool, root.Key, "plan-not-taken"))
	if result := apply("todo", personsTodo(root.Key)); result.Refusal != nil {
		t.Fatalf("the person's todo = %+v, want it taken", result.Refusal)
	}
	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Admitted || got.Generation != next || got.WorkStart.ReportedByArchitect() {
		t.Fatalf("root after the todo = %s generation %d receipt %+v, want admitted at %d with no report", got.Phase, got.Generation, got.WorkStart, next)
	}
	giveDesign(t, apply, root.Key, next)
	firstStep(t, pool, engine, root.Key)
	keptOnceAndStarted(t, pool, engine, root.Key, next, afterStop)
}

// The same with a receipt an earlier release's upgrade wrote (no claim): the promotion, not a design
// report, meets the generation the stop settled.
func TestAStopBeforeThePromotionOfAnUpgradeReceiptSettlesTheFirstPlanOnce(t *testing.T) {
	t.Parallel()
	pool, engine, root, next := stoppedBeforeReportRoot(t)
	execSQL(t, pool, `update issues set work_start = jsonb_build_object('at', now(), 'generation', generation) where key = $1`, root.Key)
	apply := applyFacts(t, pool, engine)
	if result := apply("stop-b", ownersStop(t, issueOf(t, pool, engine, root.Key), "b")); result.Refusal != nil {
		t.Fatalf("the owner's stop of b = %+v, want it taken", result.Refusal)
	}
	afterStop := len(noticesOf(t, pool, root.Key, "plan-not-taken"))
	if result := apply("todo", personsTodo(root.Key)); result.Refusal != nil {
		t.Fatalf("the person's todo = %+v, want it taken", result.Refusal)
	}
	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Admitted || got.Generation != next || got.WorkStart == nil || got.WorkStart.ReportedByArchitect() {
		t.Fatalf("root after the todo = %s generation %d receipt %+v, want admitted at %d with an upgrade receipt", got.Phase, got.Generation, got.WorkStart, next)
	}
	firstStep(t, pool, engine, root.Key)
	keptOnceAndStarted(t, pool, engine, root.Key, next, afterStop)
}
