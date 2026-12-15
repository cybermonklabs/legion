package workflowcore_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// plannedRig is a rig at planning whose planner completed its plan at c1 under its run of entry 1,
// and the report that completion carries.
func plannedRig(t *testing.T) (*rig, workflow.Handoff) {
	t.Helper()
	r := newRig(t, phase.Planning, nil)
	r.seedEntry(claim.RolePlanner, record.RunEntry{Entry: 1, Task: "plan", Given: "plan"})
	r.completed(record.PhaseRow{Role: claim.RolePlanner, Claim: "legion-legion-legion-208-planner", StepPlace: 1, HandoffCommit: "c1",
		Summary: "planned", HandoffRecord: "rec-plan", HandoffVersion: 1, HandoffReport: planBody, HandoffSession: "ses-planner"})
	return r, workflow.Handoff{Word: "plan", Version: 1, Role: "planner", Session: "ses-planner", Head: "c1", Summary: "planned", Body: planBody}
}

// The core's move enters the place the core chose and no other: a move from planning straight to
// testing, which the engine's table would never choose, stands the task at testing with the
// tester's start and the issue's testing status, and the planner's run ends as the core named it.
func TestAMoveEntersThePlaceTheCoreChose(t *testing.T) {
	t.Parallel()
	r, planned := plannedRig(t)
	tester := r.load(workflow.NewRestart(0)).Tasks[0].Line[2].Claim
	owe := workflow.Owe{Claim: tester, Role: "tester", Task: "default", Place: 3, Phase: workflow.Testing, Entry: 1, Report: planned}
	r.carry("jump", func(s *workflow.State) { s.Tasks[0].At = 3 },
		workflow.Effect{Kind: workflow.EffectOweTask, Owe: owe}, opens(owe),
		workflow.Effect{Kind: workflow.EffectEndStep, Step: workflow.StepRecord{Task: "default", Place: 1, Role: "planner", Entry: 1,
			Result: workflow.ResultPassed, Record: "rec-plan", Commit: "c1"}})
	if task := r.load(workflow.NewRestart(0)).Tasks[0]; task.At != 3 || task.State != workflow.TaskRunning {
		t.Errorf("the task stands at place %d, %s; want place 3, running", task.At, task.State)
	}
	if starts := r.starts(); len(starts) != 1 || starts[0].Role != claim.RoleTester || starts[0].Phase != phase.Testing {
		t.Errorf("the outbox holds the starts %+v, want the tester's at testing", starts)
	}
	if n := r.count(`select count(*) from issues where key = $1 and phase = 'testing' and status = 'testing'`, issueKey); n != 1 {
		t.Errorf("issues standing at testing with its status = %d, want 1", n)
	}
	if n := r.count(`select count(*) from step_starts where issue = $1 and role = 'planner' and run = 'ended' and end_commit = 'c1'`, issueKey); n != 1 {
		t.Errorf("the planner's runs ended at c1 = %d, want the core's end", n)
	}
}

// A move back into the task's implementation step enters it through the engine's move, which
// drops the merge forward that step owns, as every move into that step does.
func TestAMoveIntoTheImplementationStepDropsItsMergeForward(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	report := testerFail(t, r)
	r.completed(record.PhaseRow{Role: claim.RoleTester, Claim: claim.Token(report.Claim), StepPlace: 3, HandoffCommit: "c3", Verdict: workflow.VerdictFail,
		Summary: "two tests fail", HandoffRecord: "rec-test", HandoffVersion: 1, HandoffReport: `{"head":"c3"}`, HandoffSession: "ses-tester"})
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: "c3",
		MergeForward: &record.MergeForward{Head: "c3", Base: "main", Role: claim.RoleImplementer, Phase: phase.Testing, AskedAt: epoch}})
	implementer := r.load(workflow.NewRestart(0)).Tasks[0].Line[1].Claim
	failed := workflow.Handoff{Word: "test", Version: 1, Role: "tester", Session: "ses-tester", Head: "c3", Verdict: workflow.VerdictFail,
		Summary: "two tests fail", Body: `{"head":"c3"}`}
	owe := workflow.Owe{Claim: implementer, Role: "implementer", Task: "default", Place: 2, Phase: workflow.Implementing, Entry: 1,
		MovedBack: true, Report: failed}
	r.carry("back", func(s *workflow.State) { s.Tasks[0].At = 2 },
		workflow.Effect{Kind: workflow.EffectOweTask, Owe: owe}, opens(owe),
		workflow.Effect{Kind: workflow.EffectEndStep, Step: workflow.StepRecord{Task: "default", Place: 3, Role: "tester", Entry: 1,
			Result: workflow.ResultFailed, ReturnedTo: 2, Record: "rec-test", Commit: "c3"}})
	if n := r.count(`select count(*) from pull_requests where issue = $1 and number = 42 and merge_forward is null`, issueKey); n != 1 {
		t.Fatalf("pull requests with no merge forward = %d, want #42's dropped by the move into the implementation step", n)
	}
}

// A role's phases row of no step stands for the row of each step of that role with no row of its
// own, as record.StepRowOf reads it: the reviewer's approval on such a row is the review step's.
func TestARowOfNoStepStandsForItsRolesSteps(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing, nil)
	approved := &record.ReviewDecision{State: workflow.DecisionApproved, Head: "h4", Body: "ship it"}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleReviewer,
			Claim: "legion-legion-legion-208-reviewer", Decision: approved})
	})
	row, ok := rowOf(r.load(workflow.NewRestart(0)), "reviewer")
	if !ok || row.Task != "default" || row.Place != 4 || !reflect.DeepEqual(row.Decision, workflow.ReviewDecision{State: workflow.DecisionApproved, Head: "h4", Body: "ship it"}) {
		t.Fatalf("the reviewer's row loads as %+v (found %v), want the approval at place 4 of task default", row, ok)
	}
}

// A run whose place a later version of the plan left off its task's line still reaches the core,
// at place 0, with the phase its start recorded.
func TestARunOffItsTasksLineKeepsItsRecordedPhase(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 1, Task: "test", Given: "test"})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update step_starts set place = 9 where issue = $1 and role = 'tester'`, issueKey)
		return err
	})
	var found []workflow.Run
	for _, run := range r.load(workflow.NewRestart(0)).Runs {
		if run.Role == "tester" {
			found = append(found, run)
		}
	}
	if len(found) != 1 || found[0].Place != 0 || found[0].Phase != workflow.Testing || found[0].Entry != 1 {
		t.Fatalf("the tester's runs load as %+v, want its run of entry 1 at place 0, recorded at testing", found)
	}
}
