package daemon

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const reviewAndAccept = "implementer reviewer acceptance:owner"

// TestTheExamplePlanMergesBThenE shows which work reaches main at each merge and when C can start.
// The current daemon joins the inputs and opens E's pull request; the specification assigns that work to the tester.
func TestTheExamplePlanMergesBThenE(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	plan := examplePlan
	plan.steps = maps.Clone(plan.steps)
	plan.steps["b"] = reviewAndAccept
	plan.steps["e"] = "tester acceptance:owner"
	plan.merges = []string{"b"}
	r.giveTasksPlan(plan)
	r.openGate(phase.Implementing)
	initial := r.repo.Head(t, "main")

	r.workPlannedMergeStep("a", phase.Implementing)
	r.workPlannedMergeStep("b", phase.Implementing)
	r.workPlannedMergeStep("a", phase.Reviewing)
	r.workPlannedMergeStep("b", phase.Reviewing)
	r.signOffMergeTask("b", 3, 1)

	var first landedTaskMerge
	if got := r.mergeStarts("b"); got.retro != 0 || got.merger != 0 {
		r.requireRetroBesideMerger("b")
		r.workPlannedMergeStep("b", phase.Retro)
		first = r.landAndReport(r.takeMergeStep("b", phase.Merging))
	}

	r.workPlannedMergeStep("c", phase.Implementing)
	if first.sha != "" {
		c := r.stepOf("c", phase.Implementing, 1)
		if c.tasks["b"].state != record.TaskDone || c.tasks["d"].state == record.TaskDone || r.stepStartedBefore("c", 1, first.at) {
			t.Fatalf("C must start after B's merge is on main and before D is done: at C's first step, B=%+v D=%+v, B merged at %s",
				c.tasks["b"], c.tasks["d"], first.at)
		}
	}
	for _, step := range []struct {
		task string
		at   phase.Phase
	}{{"c", phase.Reviewing}, {"d", phase.Implementing}, {"d", phase.Reviewing}, {"e", phase.Testing}} {
		r.workPlannedMergeStep(step.task, step.at)
	}
	r.signOffMergeTask("e", 2, 1)
	r.requireRetroBesideMerger("e")
	merger, mergeStep := r.takeMergeStep("e", phase.Merging)
	retro, retroStep := r.takeMergeStep("e", phase.Retro)
	last := r.landAndReport(merger, mergeStep)
	r.retroOf(retro, retroStep)
	r.waitPhase(phase.Done)
	r.requireMainMerges("b", "e")

	r.requireMergeFiles(initial, first.sha, "b.txt")
	r.requireMergeFiles(first.sha, last.sha, "a.txt", "c.txt", "d.txt")
	r.readsTheJoinedTree(nil)
}

// TestIndependentTasksMergeBeforeTheIssueIsDone gives each independent task its own pull request
// and keeps the issue open when only the first has merged.
func TestIndependentTasksMergeBeforeTheIssueIsDone(t *testing.T) {
	t.Parallel()
	r := independentMergeTasks(t)
	initial := r.repo.Head(t, "main")
	first := r.finishIndependentMerge("a")
	r.requireFirstIndependentMerge(first)
	last := r.finishIndependentMerge("b")
	r.waitPhase(phase.Done)
	r.requireMainMerges("a", "b")
	r.requireMergeFiles(initial, first.sha, "a.txt")
	r.requireMergeFiles(first.sha, last.sha, "b.txt")
}

// TestAReturnedMergeRestartsItsStepsButNotItsRetro makes GitHub refuse A once, completes the
// returned implementation, review and acceptance, and proves that only the merger starts again.
func TestAReturnedMergeRestartsItsStepsButNotItsRetro(t *testing.T) {
	t.Parallel()
	r := independentMergeTasks(t)
	r.workPlannedMergeStep("a", phase.Reviewing)
	r.signOffMergeTask("a", 3, 1)
	r.requireRetroBesideMerger("a")
	r.workPlannedMergeStep("a", phase.Retro)
	merger, mergeStep := r.takeMergeStep("a", phase.Merging)

	before := r.repo.Head(t, "main")
	r.githubMu.Lock()
	r.refuseMergeOf = "a"
	r.githubMu.Unlock()
	r.hub("a", http.MethodPost, "/repos/"+liveRepo+"/merges", map[string]string{"base": "main", "head": mergeStep.branch}, http.StatusConflict, nil)
	if head := r.repo.Head(t, "main"); head != before {
		t.Fatalf("the refused merge moved main from %s to %s", before, head)
	}
	status, body := r.d.request(http.MethodPost, "/legion/v1/phase/backward", api.PhaseBackwardRequest{
		GrantID: merger.grant(), To: phase.Implementing, Task: "a", Reason: "GitHub refused the merge: the conflict requires a change to the task's work.",
	}, false)
	if status != http.StatusOK {
		t.Fatalf("the merger's return of A to implementation = %d %s, want 200", status, body)
	}
	merger.endTurn()

	returned := r.workPlannedMergeStep("a", phase.Implementing)
	if returned.place != 1 || r.took("a", phase.Implementing) != 2 {
		t.Fatalf("the merger's return started A at step %d, want its second run of implementation at step 1", returned.place)
	}
	r.workPlannedMergeStep("a", phase.Reviewing)
	r.signOffMergeTask("a", 3, 2)
	if got := r.mergeStarts("a"); got.retro != 1 || got.merger != 2 {
		t.Fatalf("A after its last step passed again has %d retro starts and %d merger starts, want one retro and two merger starts", got.retro, got.merger)
	}
	first := r.landAndReport(r.takeMergeStep("a", phase.Merging))
	r.requireFirstIndependentMerge(first)
	if got := r.fileAt(first.sha, "a.txt"); got != "the work of task a\nrevision 1\n" {
		t.Fatalf("A merged the wrong revision after GitHub refused it: a.txt = %q", got)
	}
	if got := r.mergeStarts("a"); got.retro != 1 || got.merger != 2 {
		t.Fatalf("A at its successful merge has %d retro starts and %d merger starts, want one retro and two merger starts", got.retro, got.merger)
	}
	r.waitSteps("one recorded retro for the returned merge of A", func(read stepRecordsRead) error {
		return onePassedMergeRetro(read, "a")
	})
	r.finishIndependentMerge("b")
	r.waitPhase(phase.Done)
	r.requireMainMerges("a", "b")
}

func independentMergeTasks(t *testing.T) *tasksRig {
	t.Helper()
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"a", "b"}, steps: map[string]string{"a": reviewAndAccept, "b": reviewAndAccept}})
	r.openGate(phase.Implementing)
	r.workPlannedMergeStep("a", phase.Implementing)
	r.workPlannedMergeStep("b", phase.Implementing)
	return r
}

func (r *tasksRig) takeMergeStep(task string, at phase.Phase) (*stepClaimant, taskStep) {
	r.t.Helper()
	return r.stepWhere("task "+task+" to start "+string(at), func(step taskStep) bool {
		return step.task == task && step.phase == string(at)
	})
}

func (r *tasksRig) workPlannedMergeStep(task string, at phase.Phase) taskStep {
	r.t.Helper()
	c, step := r.takeMergeStep(task, at)
	r.workStep(c, step)
	return step
}

func (r *tasksRig) signOffMergeTask(task string, place, attempt int) {
	t := r.t
	t.Helper()
	testwait.Eventually(t, "the owner acceptance for task "+task, func() bool {
		var open bool
		if err := r.st.Pool().QueryRow(t.Context(), `select exists(select 1 from step_starts
			where issue = $1 and generation = 1 and task = $2 and kind = 'step' and place = $3 and starts = $4 and run = 'open')`,
			r.key, task, place, attempt).Scan(&open); err != nil {
			t.Fatal(err)
		}
		return open
	})
	owner := r.worker(claim.RoleArchitect)
	owner.ownTurn()
	status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", api.SignOffRequest{GrantID: owner.grant(), Issue: r.key, Task: task}, false)
	if status != http.StatusOK {
		t.Fatalf("the owner's sign-off of task %s = %d %s, want 200", task, status, body)
	}
	var settled taskRow
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
		settled = r.taskRows()[task]
		return settled.state != "" && settled.wait != record.StepWaitAttestation
	}) {
		t.Fatalf("task %s did not settle its acceptance: %+v", task, settled)
	}
}

type mergeStarts struct{ retro, merger int64 }

func (r *tasksRig) mergeStarts(task string) mergeStarts {
	r.t.Helper()
	var got mergeStarts
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) filter (where kind = 'retro'), count(*) filter (where kind = 'merge')
		from step_starts where issue = $1 and generation = 1 and task = $2`, r.key, task).Scan(&got.retro, &got.merger); err != nil {
		r.t.Fatal(err)
	}
	return got
}

func (r *tasksRig) requireRetroBesideMerger(task string) {
	t := r.t
	t.Helper()
	if got := r.mergeStarts(task); got.retro != 1 || got.merger != 1 {
		t.Fatalf("task %s must start its retro and merger together, before either ends: got %d retro starts and %d merger starts", task, got.retro, got.merger)
	}
}

type landedTaskMerge struct {
	sha string
	at  time.Time
}

func (r *tasksRig) landAndReport(merger *stepClaimant, step taskStep) landedTaskMerge {
	r.t.Helper()
	head, sha, event, at, _ := r.landPull(step)
	testwait.Eventually(r.t, "the merge fact "+event, func() bool {
		var taken bool
		if err := r.st.Pool().QueryRow(r.t.Context(),
			"select exists(select 1 from processed_events where source = 'github' and event_id = $1)", event).Scan(&taken); err != nil {
			r.t.Fatal(err)
		}
		return taken
	})
	status, body := r.complete(merger, api.HandoffCompleteRequest{Summary: "merged task " + step.task, Commit: head})
	// The close of the last merge waits for no merger (R22), so where the issue closed first, the
	// merger's completion of the run its task's merge owes is answered as already recorded.
	closedFirst := status == http.StatusConflict && strings.Contains(body, `"HANDOFF_ALREADY_RECORDED"`) &&
		r.d.state().Issues[r.key].Phase == phase.Done
	if status != http.StatusOK && !closedFirst {
		r.t.Fatalf("the merger's completion of task %s = %d %s, want 200, or 409 HANDOFF_ALREADY_RECORDED after the close", step.task, status, body)
	}
	merger.endTurn()
	return landedTaskMerge{sha, at}
}

func (r *tasksRig) finishIndependentMerge(task string) landedTaskMerge {
	r.t.Helper()
	r.workPlannedMergeStep(task, phase.Reviewing)
	r.signOffMergeTask(task, 3, 1)
	r.requireRetroBesideMerger(task)
	r.workPlannedMergeStep(task, phase.Retro)
	return r.landAndReport(r.takeMergeStep(task, phase.Merging))
}

func (r *tasksRig) requireFirstIndependentMerge(first landedTaskMerge) {
	r.t.Helper()
	states := r.taskStates()
	issue := r.d.state().Issues[r.key]
	if states["a"] != record.TaskDone || states["b"] == record.TaskDone || issue.Phase == phase.Done || r.repo.Head(r.t, "main") != first.sha {
		r.t.Fatalf("A must merge by itself without finishing the issue before B's merge: main merge=%s, task states=%v, issue phase=%s", first.sha, states, issue.Phase)
	}
}

func (r *tasksRig) requireMainMerges(tasks ...string) {
	r.t.Helper()
	want := make([]string, len(tasks))
	for i, task := range tasks {
		want[i] = r.told[task].branch
	}
	r.githubMu.Lock()
	var got []string
	for _, pull := range r.repo.PullRequests() {
		if _, merged := r.merged[pull.Number]; merged && pull.Base == "main" && pull.State == "closed" {
			got = append(got, pull.Head)
		}
	}
	r.githubMu.Unlock()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		r.t.Fatalf("%d pull requests merged into main (%v), want %d (%v)", len(got), got, len(want), want)
	}
	if got := strings.Fields(r.git.Raw(r.repo.Dir(), "git", "log", "--first-parent", "--merges", "--format=%H", "main")); len(got) != len(want) {
		r.t.Fatalf("the real main branch has %d merge commits (%v), want %d", len(got), got, len(want))
	}
}

func (r *tasksRig) requireMergeFiles(before, after string, want ...string) {
	r.t.Helper()
	got := strings.Fields(r.git.Raw(r.repo.Dir(), "git", "diff", "--name-only", before, after))
	if !r.ancestor(before, after) || !slices.Equal(got, want) {
		r.t.Fatalf("merge %s after %s changes %v, want only %v", after, before, got, want)
	}
}

func (r *tasksRig) stepStartedBefore(task string, place int, after time.Time) bool {
	r.t.Helper()
	var at time.Time
	if err := r.st.Pool().QueryRow(r.t.Context(), `select started_at from step_starts
		where issue = $1 and generation = 1 and task = $2 and kind = 'step' and place = $3 and starts = 1`,
		r.key, task, place).Scan(&at); err != nil {
		r.t.Fatal(err)
	}
	return at.Before(after)
}

func onePassedMergeRetro(read stepRecordsRead, task string) error {
	var retros []stepRecordRead
	for _, step := range read.records() {
		if step.Task == task && step.Kind == string(record.PlaceRetro) {
			retros = append(retros, step)
		}
	}
	if len(retros) != 1 || retros[0].EndedAt == nil || retros[0].Result != "passed" {
		return fmt.Errorf("task %s's retro records: %+v, want one passed retro", task, retros)
	}
	return nil
}
