package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A Settle loads the own pull request of a task
// that stands at its merge's gate, so the move into its merge takes a merge already made and owes no
// merger start. The Lean copy states it as the loader's contract on a Settle's state
// (Cores/Workflow/MergedGate.lean GatePullLoaded; Faults/MergedGateUnloaded.lean breaks it). With no
// such task and none held for its children, it loads the pull request of a task whose merge a
// replacement pull request took (workflow.ReplacedAtMerge), so the settle's reset of that task
// writes the replacement's approval and tells its merger (core/workflow's resetForReplacement). A
// task with stale steps and no replacement needs none: its reruns carry their own reason.
func TestTheSettleLoadsThePullRequestOfTheTaskAtItsMergeGate(t *testing.T) {
	t.Parallel()
	impl := workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "impl", Implements: true}
	merge := workflow.LineStep{Phase: workflow.Merging, Role: workflow.Merger, Claim: "merger"}
	done := workflow.Task{ID: "a", Line: []workflow.LineStep{impl}, At: 1, State: workflow.TaskDone}
	atGate := workflow.Task{ID: "m", Line: []workflow.LineStep{impl, merge}, At: 1, State: workflow.TaskRunning,
		Wait: workflow.WaitAttestation}
	running := atGate
	running.Wait = ""
	held := workflow.Task{ID: "h", Line: []workflow.LineStep{impl, merge}, At: 2, State: workflow.TaskHeldForChildren}
	replaced := workflow.Task{ID: "r", Line: []workflow.LineStep{impl, merge}, At: 2, State: workflow.TaskRunning,
		PullState: workflow.PullRequestOpen, PullRepo: "o/r", PullNumber: 8, MergePull: 7}
	bound := replaced
	bound.MergePull = 8
	rerun := bound
	rerun.Reruns, rerun.RerunWhy = []int64{1}, "a review was dismissed"
	for _, c := range []struct {
		name  string
		tasks []workflow.Task
		want  string
		ok    bool
	}{
		{name: "a task at its merge gate", tasks: []workflow.Task{done, atGate}, want: "m", ok: true},
		{name: "a task held for its children", tasks: []workflow.Task{done, held}, want: "h", ok: true},
		{name: "the task at its merge gate before a held task", tasks: []workflow.Task{held, atGate}, want: "m", ok: true},
		{name: "a task at its last step that waits for nothing", tasks: []workflow.Task{done, running}, want: "", ok: false},
		{name: "a task whose merge a replacement took", tasks: []workflow.Task{done, replaced}, want: "r", ok: true},
		{name: "the task held for its children before a replaced one", tasks: []workflow.Task{replaced, held}, want: "h", ok: true},
		{name: "a task at its merge on its own pull request", tasks: []workflow.Task{done, bound}, want: "", ok: false},
		{name: "a task at its merge with stale steps and no replacement", tasks: []workflow.Task{done, rerun}, want: "", ok: false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got, ok := workflowcore.SettleSubject(c.tasks); got != c.want || ok != c.ok {
				t.Errorf("the Settle loads the pull request of %q (%v), want %q (%v)", got, ok, c.want, c.ok)
			}
		})
	}
}

// The same decision on the record: a Settle of an issue whose task waits for attestation at its
// owner's acceptance, the last step before its retro and merge, loads that task's own pull request
// as the state's, merged to main, and the task reads it merged to main (not into another issue's
// branch). Before the decision the Settle loaded a pull request only for a task held for its
// children, so the state held none here.
func TestASettleLoadsThePullRequestOfTheTaskWaitingAtItsMergeGate(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Accepting, nil)
	r.seedPullRequest(record.PullRequest{State: record.PullRequestMerged, HeadSHA: "h4"})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update plan_tasks set state = 'running', step_wait = 'attestation', step_wait_since = now() where issue = $1`, issueKey)
		return err
	})
	s := r.load(workflow.NewSettle(0))
	if len(s.Tasks) != 1 || !workflow.WaitsAtMergeGate(s.Tasks[0]) {
		t.Fatalf("the Settle loads the tasks %+v, want the one task default waiting at its merge's gate: this case proves nothing", s.Tasks)
	}
	if task := s.Tasks[0]; task.PullState != workflow.PullRequestMerged || task.PullMergedIntoIssueBase {
		t.Errorf("the task reads its pull request %q, merged into another issue's branch %v; want merged to main", task.PullState,
			task.PullMergedIntoIssueBase)
	}
	if pr := s.PullRequest; pr.Task != "default" || pr.Number != 42 || pr.State != workflow.PullRequestMerged || pr.Head != "h4" {
		t.Fatalf("the Settle loads the pull request %+v, want the task default's own, #42 merged at h4", pr)
	}
}
