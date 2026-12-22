package workflowcore_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// After a generation clear the role's entry goes on from the highest the record holds for it, as
// the engine raises it: a reviewer whose run of an earlier generation raised entry 3 is owed entry
// 4 by the tester's pass, and the engine's start raises the same.
func TestAnEntryGoesOnFromTheHighestAnEarlierGenerationLeft(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	r.seedEntry(claim.RoleReviewer, record.RunEntry{Entry: 3, Task: "review", Given: "review"})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update step_starts set generation = 6, run = 'ended' where issue = $1 and role = 'reviewer'`, issueKey)
		return err
	})
	report := testerFail(t, r)
	report.Key, report.Verdict = "handoff:LEGION-208:7:7:7:tester:testing:default:0:1:c3:pass", workflow.VerdictPass
	if entries := r.load(workflow.NewReport(0, report)).Entries; !reflect.DeepEqual(entries,
		[]workflow.RoleEntry{{Role: "reviewer", Entry: 3}, {Role: "tester", Entry: 1}}) {
		t.Fatalf("the state's entries = %+v, want the reviewer's 3 of the earlier generation and the tester's 1", entries)
	}
	got := r.apply(report.Key, workflow.NewReport(0, report))
	effects := workflowEffects(got.Effects)
	if answer := workflowcore.AnswerOf(got); answer != (workflowcore.Answer{}) || len(effects) == 0 || effects[0].Kind != workflow.EffectOweTask ||
		effects[0].Owe.Role != "reviewer" || effects[0].Owe.Entry != 4 {
		t.Fatalf("the tester's pass was answered %+v with %+v, want the reviewer owed entry 4", answer, got.Effects)
	}
	if starts := r.starts(); len(starts) != 1 || starts[0].Role != claim.RoleReviewer || starts[0].Entry != 4 {
		t.Fatalf("the outbox holds the starts %+v, want the reviewer's at entry 4", starts)
	}
}

func TestTheLoaderInterleavesNumberedAndUnnumberedRunsInKeyOrder(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	// Keep the tester unnumbered so its run must be interleaved with the numbered runs.
	r.seedEntry(claim.RolePlanner, record.RunEntry{Entry: 2, Task: "plan", Given: "plan"})
	r.seedEntry(claim.RoleReviewer, record.RunEntry{Entry: 1, Task: "review", Given: "review"})

	type runKey struct {
		task  string
		place int64
		role  string
		entry int64
	}
	runs := r.load(workflow.Event{}).Runs
	got := make([]runKey, len(runs))
	for i, run := range runs {
		got[i] = runKey{run.Task, run.Place, run.Role, run.Entry}
	}
	want := []runKey{
		{"default", 1, "planner", 2},
		{"default", 3, "tester", 0},
		{"default", 4, "reviewer", 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the loaded run keys (task, place, role, entry) = %v, want %v", got, want)
	}
}

// A move into the merge over a pull request GitHub already merged as the issue's own takes that
// merge through the engine's move: no merger starts, the merge step's record is written whole, and
// the task is done at its merge.
func TestAMergeAlreadyMadeIsTakenAtTheMoveIntoMerging(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Accepting, nil)
	r.seedPullRequest(record.PullRequest{State: record.PullRequestMerged, HeadSHA: "m1"})
	s := r.load(workflow.Event{})
	if s.CloseHeld {
		t.Fatal("the state reads the close held, want it free: no link holds it and no boot is awaited")
	}
	merger := s.Tasks[0].Line[6].Claim
	r.carry("take", func(s *workflow.State) { s.Tasks[0].At, s.Tasks[0].State = 7, workflow.TaskVerifying },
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
