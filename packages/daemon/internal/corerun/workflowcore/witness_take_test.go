package workflowcore_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A task that holds a witness that its work is on main before its take (the earlier merge of its
// own pull request to main, the core's keepWitness) still takes its merge through the engine's move:
// the take keeps that witness and raises no TakenMerge, so Save reads the take from the task
// standing verifying at its merge (tookMerge) and leaves the move to the take's carrier, which claims
// it. No merger starts, the task stands at its merge, and its one mark is the witness.
//
// The fault it catches is Save reading the take from a rise of TakenMerge alone: the move is then
// left as no take, the take finds no move left to it, and the apply fails ("the step moved the task
// into its merge place in no move Save left", Core.takeMerge).
func TestATakeOfATaskThatHoldsAWitnessIsLeftToTheTake(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Accepting, nil)
	r.seedPullRequest(record.PullRequest{State: record.PullRequestMerged, HeadSHA: "m1"})
	witness := workflow.PullRequestKey{Repo: s5Repo, Number: 42}
	r.carry("witness", func(s *workflow.State) { s.Tasks[0].TakenMerge = witness })
	s := r.load(workflow.Event{})
	if s.Tasks[0].TakenMerge != witness {
		t.Fatalf("premise: the task reloads TakenMerge %+v, want its witness %+v", s.Tasks[0].TakenMerge, witness)
	}
	merger := s.Tasks[0].Line[6].Claim
	r.carry("take", func(s *workflow.State) { s.Tasks[0].At, s.Tasks[0].State = 7, workflow.TaskVerifying },
		workflow.Effect{Kind: workflow.EffectTakeMerge, Step: workflow.StepRecord{Task: "default", Place: 7, Role: "merger", Claim: merger},
			Merge: witness})
	for _, start := range r.starts() {
		if start.Role == claim.RoleMerger {
			t.Fatalf("the outbox holds the merger's start %+v, want none: nobody runs a merge already made", start)
		}
	}
	task := r.load(workflow.Event{}).Tasks[0]
	if task.At != 7 || task.State != workflow.TaskVerifying && task.State != workflow.TaskDone || task.TakenMerge != witness {
		t.Errorf("the task stands at place %d, %s, TakenMerge %+v; want its merge, place 7, verifying or done, with its witness %+v",
			task.At, task.State, task.TakenMerge, witness)
	}
	if marks := s5TakenMergeMarks(r, 7); !slices.Equal(marks, []string{issueKey + ":7:default:" + s5Repo + "#42"}) {
		t.Errorf("the taken-merge marks = %q, want the witness's one mark", marks)
	}
}

// A step that keeps a witness that the task's work is on main while it moves the task on and takes
// no merge (a hold ended on the merge of its own pull request to main, the core's applyOnMain) is a
// move Save writes as any other: here into the owner's step, which the engine's move enters. The
// witness is marked in the same apply, and the task reloads it.
//
// The fault it catches is Save reading a take from the rise of TakenMerge: the move is then left
// to a take that never comes, and the apply fails ("no take of a merge claimed that move",
// Core.SettleFact).
func TestAWitnessKeptInAMoveOnLeavesNoTake(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing, nil)
	r.seedPullRequest(record.PullRequest{State: record.PullRequestMerged, HeadSHA: "m1"})
	witness := workflow.PullRequestKey{Repo: s5Repo, Number: 42}
	r.carry("on-main", func(s *workflow.State) { s.Tasks[0].At, s.Tasks[0].TakenMerge = 5, witness })
	if n := r.count(`select count(*) from issues where key = $1 and phase = 'accepting'`, issueKey); n != 1 {
		t.Errorf("issues standing at accepting = %d, want 1", n)
	}
	if n := r.count(`select count(*) from step_starts where issue = $1 and kind = 'step' and place = 5`, issueKey); n != 1 {
		t.Errorf("runs of the accepting step = %d, want the one its start opens", n)
	}
	if task := r.load(workflow.Event{}).Tasks[0]; task.At != 5 || task.TakenMerge != witness {
		t.Errorf("the task stands at place %d with TakenMerge %+v; want place 5 with its witness %+v", task.At, task.TakenMerge, witness)
	}
	if marks := s5TakenMergeMarks(r, 7); !slices.Equal(marks, []string{issueKey + ":7:default:" + s5Repo + "#42"}) {
		t.Errorf("the taken-merge marks = %q, want the witness's one mark", marks)
	}
}
