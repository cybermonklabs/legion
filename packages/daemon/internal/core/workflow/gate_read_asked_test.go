package workflow_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// gateReadState is an attesting plan where task "m" waits for attestation at its implementing
// place, its last step before its merge, its implementer row completed and its run given, and task
// "o" is not done. "m"'s move reads the merge's gate, which "o" keeps shut. doc.go "To settle the
// attestations": before the gate is read, the ancestry read m's attestation waits for is asked
// (read_attestations), once in a step.
func gateReadState(oDone bool) workflow.State {
	impl := workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Implements: true}
	o := workflow.Task{ID: "o", At: 1, State: workflow.TaskRunning, Line: []workflow.LineStep{impl}}
	if oDone {
		o.State = workflow.TaskDone
	}
	return workflow.State{
		Issue: "LEG-7", Generation: 1, Attests: true,
		Tasks: []workflow.Task{
			{ID: "m", At: 1, State: workflow.TaskRunning, Wait: workflow.WaitAttestation,
				Line: []workflow.LineStep{impl, {Phase: workflow.Merging, Role: workflow.Merger}}},
			o,
		},
		Rows: []workflow.Row{{Task: "m", Place: 1, Role: workflow.Implementer, Completed: 1}},
		Runs: []workflow.Run{{Task: "m", Place: 1, Role: workflow.Implementer, Entry: 1, Given: true}},
	}
}

func readsOf(effects []workflow.Effect, task string) int {
	n := 0
	for _, effect := range effects {
		if effect.Kind == workflow.EffectReadInputs && effect.Inputs.Task == task {
			n++
		}
	}
	return n
}

// A gate that another task keeps shut still asks the read m's attestation waits for: the read comes
// before the gate is read, not only where every other task is done.
func TestSettleAsksTheReadBeforeAShutGate(t *testing.T) {
	_, effects := workflow.Step(gateReadState(false), workflow.NewSettle(300))
	if got := readsOf(effects, "m"); got != 1 {
		t.Fatalf("gate shut by o: read_attestations of m = %d, want 1; effects = %+v", got, effects)
	}
}

// The control: with o done the gate is read and the read is asked, so the check above can fail for
// the reason it names and not because this state never asks a read.
func TestSettleAsksTheReadWhereEveryOtherTaskIsDone(t *testing.T) {
	_, effects := workflow.Step(gateReadState(true), workflow.NewSettle(300))
	if got := readsOf(effects, "m"); got != 1 {
		t.Fatalf("control, o done: read_attestations of m = %d, want 1; effects = %+v", got, effects)
	}
}

func TestReviewBindsApprovalOnlyWhenTheGateLetsItMove(t *testing.T) {
	t.Parallel()
	const reviewed = "approved-head"
	const reviewer = "LEG-7/reviewer"
	const handoff = `{"review":"gate passed"}`
	for _, tc := range []struct {
		name         string
		open         bool
		runPull      int64
		noRun        bool
		gitHubVote   string
		noCompletion bool
		focusedHead  string
		wantMove     bool
		wantPull     int64
	}{
		{name: "completion, gate open", open: true, runPull: 43, wantMove: true, wantPull: 43},
		{name: "App vote without a completion, gate open", open: true, runPull: 43, gitHubVote: "app", noCompletion: true},
		{name: "person vote without a completion, gate open", open: true, runPull: 43, gitHubVote: "person", noCompletion: true},
		{name: "App vote and legacy report, gate open", open: true, runPull: 43, gitHubVote: "app"},
		{name: "person vote and legacy report, gate open", open: true, runPull: 43, gitHubVote: "person"},
		{name: "completion, gate closed", runPull: 43},
		{name: "person vote, gate closed", runPull: 43, gitHubVote: "person"},
		{name: "a run that names no pull request does not bind the slot", open: true, wantMove: true},
		{name: "no run falls back to the task pull request", open: true, noRun: true, wantMove: true, wantPull: 42},
		{name: "focused pull request has approval of the reviewed head", open: true, runPull: 42, focusedHead: reviewed, wantMove: true, wantPull: 42},
		{name: "focused pull request has approval of another head", open: true, runPull: 42, focusedHead: "other-head"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := gateReadState(tc.open)
			task := &start.Tasks[0]
			task.Line[0] = workflow.LineStep{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: reviewer, Implements: true}
			task.PullState, task.PullHead, task.PullNumber, task.PullRepo = workflow.PullRequestOpen, reviewed, 42, "o/r"
			task.PassedHead, task.JoinedHead, task.ReadComparedKnown = reviewed, reviewed, true
			task.JoinedInputs = []workflow.Input{{Key: "head:m", Head: reviewed}}
			// The focused pull request need not belong to the task that moves.
			start.PullRequest.Number = 41
			if tc.focusedHead != "" {
				start.PullRequest = workflow.PullRequest{State: workflow.PullRequestOpen, Head: reviewed, Repo: "o/r", Number: 42,
					Approval: workflow.Approval{Yes: true, Head: tc.focusedHead}}
			}
			row := &start.Rows[0]
			row.Role, row.Claim, row.Commit, row.Verdict, row.Report = workflow.Reviewer, reviewer, reviewed, workflow.VerdictPass, handoff
			row.Decision = workflow.ReviewDecision{State: workflow.DecisionApproved, Head: reviewed, Body: handoff, Entry: 7}
			if tc.gitHubVote != "" {
				row.Verdict, row.Decision.Review = "", 5
				row.Decision.Person = tc.gitHubVote == "person"
			}
			start.Runs[0].Role, start.Runs[0].Claim, start.Runs[0].Entry = workflow.Reviewer, reviewer, 7
			start.Runs[0].PullRequest = tc.runPull
			wantEntry := int64(7)
			if tc.noRun {
				start.Runs, wantEntry = nil, 0
			}
			if tc.noCompletion {
				row.Completed, row.Commit, row.Report = 0, "", ""
			}

			next, effects := workflow.Step(start, workflow.NewSettle(300))
			if moved := next.Tasks[0].At == 2; moved != tc.wantMove {
				t.Fatalf("the review moved = %t, want %t; task %+v, effects %+v", moved, tc.wantMove, next.Tasks[0], effects)
			}
			count := 0
			for i, effect := range effects {
				if effect.Kind == workflow.EffectBindApproval {
					count++
					if want := (workflow.ApprovalBinding{Task: "m", Head: reviewed, Entry: wantEntry, PullRequest: tc.wantPull}); effect.Bind != want || i != 0 {
						t.Errorf("binding = %+v at %d, want %+v before effects of the move", effect.Bind, i, want)
					}
				}
			}
			if count > 1 || (count == 1) != (tc.wantPull != 0) {
				t.Fatalf("binding effects = %d, want one exactly when the review moves on a selected pull request; effects %+v", count, effects)
			}
		})
	}
}
