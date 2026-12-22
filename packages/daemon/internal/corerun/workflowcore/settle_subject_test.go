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
// (Cores/Workflow/MergedGate.lean GatePullLoaded; Faults/MergedGateUnloaded.lean breaks it). A task
// signed off at its owner's acceptance comes after those two: the settle's sign-off pass moves it into
// the step after the acceptance, whose start reads its pull request as a report's does.
func TestTheSettleLoadsThePullRequestOfTheTaskAtItsMergeGate(t *testing.T) {
	t.Parallel()
	impl := workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "impl", Implements: true}
	merge := workflow.LineStep{Phase: workflow.Merging, Role: workflow.Merger, Claim: "merger"}
	accept := workflow.LineStep{Phase: workflow.Accepting, Role: workflow.Architect, Claim: "owner", Owner: true}
	done := workflow.Task{ID: "a", Line: []workflow.LineStep{impl}, At: 1, State: workflow.TaskDone}
	atGate := workflow.Task{ID: "m", Line: []workflow.LineStep{impl, merge}, At: 1, State: workflow.TaskRunning,
		Wait: workflow.WaitAttestation}
	running := atGate
	running.Wait = ""
	held := workflow.Task{ID: "h", Line: []workflow.LineStep{impl, merge}, At: 2, State: workflow.TaskHeldForChildren}
	accepting := workflow.Task{ID: "s", Line: []workflow.LineStep{impl, accept, merge}, At: 2, State: workflow.TaskRunning}
	signedOff := []workflow.Row{{Task: "s", Place: 2, Role: workflow.Architect, Completed: 100}}
	acceptingFirst := workflow.Task{ID: "f", Line: []workflow.LineStep{accept, merge}, At: 1, State: workflow.TaskRunning}
	signedOffFirst := []workflow.Row{{Task: "f", Place: 1, Role: workflow.Architect, Completed: 100}}
	otherRole := []workflow.Row{{Task: "s", Place: 2, Role: workflow.Reviewer, Completed: 100}}
	for _, c := range []struct {
		name  string
		tasks []workflow.Task
		rows  []workflow.Row
		want  string
		ok    bool
	}{
		{name: "a task at its merge gate", tasks: []workflow.Task{done, atGate}, want: "m", ok: true},
		{name: "a task held for its children", tasks: []workflow.Task{done, held}, want: "h", ok: true},
		{name: "the task at its merge gate before a held task", tasks: []workflow.Task{held, atGate}, want: "m", ok: true},
		{name: "a task at its last step that waits for nothing", tasks: []workflow.Task{done, running}, want: "", ok: false},
		{name: "a task signed off at its owner's acceptance", tasks: []workflow.Task{done, accepting}, rows: signedOff, want: "s", ok: true},
		{name: "a task at its owner's acceptance with no sign-off", tasks: []workflow.Task{done, accepting}, want: "", ok: false},
		{name: "a held task before a signed-off task", tasks: []workflow.Task{accepting, held}, rows: signedOff, want: "h", ok: true},
		// The core's own reading of a sign-off (workflow.SignedOff), not a second one: an acceptance with no
		// step before it is signed off too (signoff-joined-head's rule, carried into the core), and a
		// completed row of another role is no sign-off.
		{name: "a sign-off of an acceptance with no step before it", tasks: []workflow.Task{done, acceptingFirst}, rows: signedOffFirst, want: "f", ok: true},
		{name: "a completed row of another role at the acceptance's place", tasks: []workflow.Task{done, accepting}, rows: otherRole, want: "", ok: false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got, ok := workflowcore.SettleSubject(workflow.State{Tasks: c.tasks, Rows: c.rows}); got != c.want || ok != c.ok {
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
