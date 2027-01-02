package workflowcore_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun/workflowcore"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAMergeAlreadyMadeIsTakenBehindACarrierThatRunsTheQueuedStarts(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Accepting)
	r.seedPullRequest(record.PullRequest{State: record.PullRequestMerged, HeadSHA: "m1"})
	s := r.load(workflow.Event{})
	merger := s.Tasks[0].Line[6].Claim
	r.carry("take-behind-a-rating", func(s *workflow.State) { s.Tasks[0].At, s.Tasks[0].State = 7, workflow.TaskVerifying },
		workflow.Effect{Kind: workflow.EffectRateRetro, Step: workflow.StepRecord{Task: "default", Place: 6, Role: "implementer", Rating: 4, Reason: "it fit"}},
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

func TestAMoveIntoVerifyingNoTakeClaimsFailsTheApply(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Accepting)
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
