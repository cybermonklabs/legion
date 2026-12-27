package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	mergeTaskANumber = 42
	mergeTaskBNumber = 44
	mergeTaskAHead   = headOne
	mergeTaskBHead   = headTwo
	mergeTaskASHA    = waitRootMerge
	mergeTaskBSHA    = waitLaterMerge
)

type mergingTask struct {
	id     string
	number int
	head   string
	sha    string
	branch string
}

var mergingTasksOfIssue = map[string]mergingTask{
	"a": {id: "a", number: mergeTaskANumber, head: mergeTaskAHead, sha: mergeTaskASHA, branch: "legion/" + waitRoot},
	"b": {id: "b", number: mergeTaskBNumber, head: mergeTaskBHead, sha: mergeTaskBSHA, branch: "legion/" + waitRoot + ".b"},
}

// twoMergingTasks seeds one issue in merging whose plan holds two tasks that each merge their own
// work: neither needs the other and neither opts out, so plan.TaskMerges answers true for both.
// Each task holds its own branch and its own pull request.
func twoMergingTasks(t *testing.T) *waitRig {
	t.Helper()
	rig := newWaitRig(t, "")
	seedTreeLifecycle(t, rig.pool, waitRoot)
	seedIssue(t, rig.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot,
		Project: "LEGION", Title: "root", Phase: phase.Merging, Generation: waitGeneration, Status: "retro", DispatchStatus: "retro",
		Rank: "U", LastDispatchSeq: 1})
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleMerger, Claim: "root-merger", HandoffCommit: mergeTaskAHead})
	seedTasks(t, rig.pool, waitRoot, waitGeneration,
		planTask{id: "a", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"},
			state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}},
		planTask{id: "b", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer-2", "tester-2"},
			state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}})
	for _, task := range []mergingTask{mergingTasksOfIssue["a"], mergingTasksOfIssue["b"]} {
		seedTaskBranch(t, rig.pool, waitRoot, task.id, task.branch)
		seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: task.number,
			Branch: task.branch, Base: "main", HeadSHA: task.head, Failing: []string{}})
	}
	plan := storedPlanOf(t, rig, waitRoot, waitGeneration)
	if !plan.TaskMerges("a") || !plan.TaskMerges("b") {
		t.Fatalf("the seeded plan merges %v, want both a and b: this case decides nothing otherwise", plan.MergingTasks())
	}
	return rig
}

// deliveredBy is the read that judges a task's delivery: phaseFinishedBy answers the pull request
// whose merge finished that task's merging act, and the task is the whole of what it reads.
func deliveredBy(t *testing.T, rig *waitRig, task string) *record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		pr, err = phaseFinishedBy(t.Context(), rig.engine.store, rig.engine.cfg.RepositoryRenames, tx, waitRoot, task, phase.Merging)
		return err
	})
	return pr
}

func taskStandsDelivered(t *testing.T, rig *waitRig, task string) bool {
	t.Helper()
	plan := storedPlanOf(t, rig, waitRoot, waitGeneration)
	row, found := plan.TaskOf(task)
	if !found {
		t.Fatalf("the plan of %s holds no task %s", waitRoot, task)
	}
	return plan.TaskDelivered(row)
}

// mergesItsOwnWork records the merge of one task's own pull request and takes it for that task.
func mergesItsOwnWork(t *testing.T, rig *waitRig, task mergingTask) {
	t.Helper()
	if _, err := rig.pool.Exec(t.Context(), `update pull_requests set state = 'merged', merge_sha = $3, merged_at = $4
		where repo = $1 and number = $2`, waitRepo, task.number, task.sha, rig.now); err != nil {
		t.Fatalf("record the merge of #%d, the pull request of task %s: %v", task.number, task.id, err)
	}
	rig.now = rig.now.Add(time.Minute)
	issue := rig.issue(waitRoot)
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		return rig.engine.TakeMerge(ctx, tx, issue, task.id, waitRepo, task.number, false)
	})
}

func numberOf(pr *record.PullRequest) int {
	if pr == nil {
		return 0
	}
	return pr.Number
}

// Two tasks of one issue each merge their own work, and each one's delivery is judged on its own
// merge: the merge of the first delivers that task alone and leaves the second where it stood,
// whichever of the two merges first.
func TestEachMergingTaskOfAnIssueIsDeliveredOnItsOwnMerge(t *testing.T) {
	t.Parallel()
	for _, order := range [][2]string{{"a", "b"}, {"b", "a"}} {
		first, second := mergingTasksOfIssue[order[0]], mergingTasksOfIssue[order[1]]
		t.Run("task "+first.id+" merges first, then task "+second.id, func(t *testing.T) {
			t.Parallel()
			rig := twoMergingTasks(t)
			if deliveredBy(t, rig, first.id) != nil || deliveredBy(t, rig, second.id) != nil ||
				taskStandsDelivered(t, rig, first.id) || taskStandsDelivered(t, rig, second.id) {
				t.Fatalf("a task of %s stands delivered before either merge, so this case decides nothing", waitRoot)
			}

			mergesItsOwnWork(t, rig, first)
			firstPR, secondPR := deliveredBy(t, rig, first.id), deliveredBy(t, rig, second.id)
			t.Logf("MEASURED after task %s merged #%d: task %s is judged on #%d (delivered %t), task %s on #%d (delivered %t)",
				first.id, first.number, first.id, numberOf(firstPR), taskStandsDelivered(t, rig, first.id),
				second.id, numberOf(secondPR), taskStandsDelivered(t, rig, second.id))
			if numberOf(firstPR) != first.number {
				t.Errorf("task %s of %s is judged on #%d, want its own #%d", first.id, waitRoot, numberOf(firstPR), first.number)
			}
			if !taskStandsDelivered(t, rig, first.id) {
				t.Errorf("task %s of %s does not stand delivered after its own merge", first.id, waitRoot)
			}
			if secondPR != nil {
				t.Errorf("task %s of %s is judged on #%d after task %s merged #%d, want no merge of its own yet",
					second.id, waitRoot, numberOf(secondPR), first.id, first.number)
			}
			if taskStandsDelivered(t, rig, second.id) {
				t.Errorf("task %s of %s stands delivered on the merge of task %s, want each task delivered on its own merge",
					second.id, waitRoot, first.id)
			}

			mergesItsOwnWork(t, rig, second)
			firstPR, secondPR = deliveredBy(t, rig, first.id), deliveredBy(t, rig, second.id)
			t.Logf("MEASURED after task %s merged #%d too: task %s is judged on #%d, task %s on #%d",
				second.id, second.number, first.id, numberOf(firstPR), second.id, numberOf(secondPR))
			if numberOf(secondPR) != second.number {
				t.Errorf("task %s of %s is judged on #%d, want its own #%d", second.id, waitRoot, numberOf(secondPR), second.number)
			}
			if numberOf(firstPR) != first.number {
				t.Errorf("task %s of %s is judged on #%d once task %s merged too, want its own #%d kept",
					first.id, waitRoot, numberOf(firstPR), second.id, first.number)
			}
			if !taskStandsDelivered(t, rig, first.id) || !taskStandsDelivered(t, rig, second.id) {
				t.Errorf("after both merges task %s stands delivered %t and task %s %t, want both", first.id,
					taskStandsDelivered(t, rig, first.id), second.id, taskStandsDelivered(t, rig, second.id))
			}
		})
	}
}
