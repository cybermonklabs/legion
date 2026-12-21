package workflowcore_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A move into the merge over a pull request GitHub already merged as the issue's own takes that
// merge through the engine's move also where the step emits, before the take, a carrier that runs
// the apply's queued starts: here the ancestry read the core asks of a passed task (finishAttested,
// at the head of the merge's gate), whose carrier is not early and so runs the queued starts first
// (Core.Carry). Save leaves the move into the merge to the take (save.go's deferMove); the take
// finds that move still left to it, so no merger starts, the merge step's record is written whole
// once, and the task stands at its merge.
//
// The fault it catches is the queued starts writing every move Save left (runStarts), the take's
// move among them, before the take's carrier claims it: the take then finds no move left and the
// apply fails ("the step moved the task into its merge place in no move Save left", Core.takeMerge).
// TestAMergeAlreadyMadeIsTakenAtTheMoveIntoMerging is the same step with the take alone.
func TestAMergeAlreadyMadeIsTakenBehindACarrierThatRunsTheQueuedStarts(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Accepting, nil)
	r.seedPullRequest(record.PullRequest{State: record.PullRequestMerged, HeadSHA: "m1"})
	s := r.load(workflow.Event{})
	merger := s.Tasks[0].Line[6].Claim
	r.carry("take-behind-a-read", func(s *workflow.State) { s.Tasks[0].At, s.Tasks[0].State = 7, workflow.TaskVerifying },
		workflow.Effect{Kind: workflow.EffectReadInputs, Inputs: workflow.ReadInputs{Task: "default", Attempt: 1, Position: 5, Entry: 1}},
		workflow.Effect{Kind: workflow.EffectTakeMerge, Step: workflow.StepRecord{Task: "default", Place: 7, Role: "merger", Claim: merger},
			Merge: workflow.PullRequestKey{Repo: "sjawhar/legion", Number: 42}})
	for _, start := range r.starts() {
		if start.Role == claim.RoleMerger {
			t.Fatalf("the outbox holds the merger's start %+v, want none: nobody runs a merge already made", start)
		}
	}
	var merged int
	for _, write := range payloads[record.StepRecord](r, record.StepRecord{}.OutboxKind()) {
		if write.Kind == string(record.PlaceMerge) && write.Result != nil {
			merged++
		}
	}
	if merged != 1 {
		t.Errorf("the merge step's ended records = %d, want its record written whole once", merged)
	}
	if task := r.load(workflow.Event{}).Tasks[0]; task.At != 7 || task.State != workflow.TaskVerifying && task.State != workflow.TaskDone {
		t.Errorf("the task stands at place %d, %s; want its merge, place 7, verifying or done", task.At, task.State)
	}
}

// A move into verifying that no take of a merge claims fails the apply, naming the task and its
// place: runStarts leaves such a move for the take's claim, so where no take claims it the move is
// written by no one, and the apply must not commit as though it were. The step here moves the task
// from the owner's acceptance into its merge, verifying, and emits no take_merge.
func TestAMoveIntoVerifyingNoTakeClaimsFailsTheApply(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Accepting, nil)
	before := r.load(workflow.Event{}).Tasks[0]
	_, err := r.scripted(func(s *workflow.State) { s.Tasks[0].At, s.Tasks[0].State = 7, workflow.TaskVerifying }).
		Apply(r.t.Context(), issueKey, "unclaimed-verifying", workflowcore.Event(issueKey, workflow.Event{}))
	if err == nil || !strings.Contains(err.Error(), "task default") || !strings.Contains(err.Error(), "place 7") {
		t.Fatalf("the apply answered %v, want it failed naming task default and place 7", err)
	}
	if task := r.load(workflow.Event{}).Tasks[0]; task.At != before.At || task.State != before.State {
		t.Errorf("the task stands at place %d, %s after the failed apply; want place %d, %s, as before it", task.At, task.State, before.At, before.State)
	}
}
