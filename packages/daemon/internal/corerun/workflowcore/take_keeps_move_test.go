package workflowcore_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
)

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

func heldAtItsMerge(t *testing.T, overRun bool) *rig {
	t.Helper()
	r := newRig(t, phase.Admitted, nil)
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.TransactScoped(t.Context(), r.facts, "open the tree lifecycle", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := treelifecycle.Open(ctx, tx, project, issueKey, treelifecycle.AuthorityWorkflow)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.MarkRunStarted(ctx, tx, issueKey, 7, issueKey, epoch.Add(-time.Hour), true); err != nil {
			return err
		}
		issue, err := records.Issue(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		issue.Hold = &record.Hold{From: phase.Merging, Reason: record.HoldForChildren}
		_, err = recordtest.SeedAt(ctx, tx, records, *issue, phase.Held)
		return err
	})
	r.seedPullRequest(record.PullRequest{State: record.PullRequestMerged, HeadSHA: "m1"})
	if !overRun {
		return r
	}
	line := r.load(workflow.Event{}).Tasks[0].Line
	at := slices.IndexFunc(line, func(step workflow.LineStep) bool { return step.Role == string(claim.RoleReviewer) })
	if at < 0 {
		t.Fatalf("the task's line %+v holds no reviewer's step", line)
	}
	reviewer, position := claim.Token(line[at].Claim), at+1
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		task, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, "default")
		if err != nil {
			return err
		}
		started := epoch.Add(-30 * time.Minute)
		_, err = records.StartRun(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: position}, record.RunStart{Claim: reviewer,
			StartedAt: started, Entry: record.RunEntry{Entry: 1, Task: "Review default."}, Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: engine.StepID(issueKey, 7, ref.Place(), ref.Starts()), Task: "default", Step: position,
					Kind: record.PlaceStep, Role: string(claim.RoleReviewer), Agent: string(reviewer), Generation: 7, StartedAt: &started}
			}})
		return err
	})
	return r
}

func TestAHeldTasksReleaseTakesItsMergeBehindTheEndOfAnOverRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		overRun bool
	}{
		{name: "an over run ends in the same settle", overRun: true},
		{name: "control: no over run", overRun: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := heldAtItsMerge(t, tc.overRun)
			s := r.load(workflow.NewSettle(ms(epoch)))
			task := s.Tasks[0]
			merge := int64(len(task.Line))
			open := 0
			if tc.overRun {
				open = 1
			}
			if task.State != workflow.TaskHeldForChildren || task.At != merge || task.Line[merge-1].Phase != workflow.Merging ||
				slices.ContainsFunc(task.Line, func(step workflow.LineStep) bool { return step.Phase == workflow.Retro }) ||
				task.PullState != workflow.PullRequestMerged || s.CloseHeld || s.OutOfWorkflow || s.Lingers || s.TreeWaits ||
				len(s.OpenRuns) != open {
				t.Fatalf("the settle loads task %+v, close held %t, out of the workflow %t, lingers %t, tree waits %t, open runs %+v; want it held for its children at its merge on the line of the retro beside the merge, its own pull request merged, the close free, its tree running and %d open run: this case proves nothing",
					task, s.CloseHeld, s.OutOfWorkflow, s.Lingers, s.TreeWaits, s.OpenRuns, open)
			}
			r.apply("settle", workflow.NewSettle(ms(epoch)))
			for _, start := range r.starts() {
				if start.Role == claim.RoleMerger {
					t.Fatalf("the outbox holds the merger's start %+v, want none: nobody runs a merge already made", start)
				}
			}
			if after := r.load(workflow.Event{}).Tasks[0]; after.At != merge || after.State != workflow.TaskVerifying && after.State != workflow.TaskDone {
				t.Errorf("the task stands at place %d, %s; want its merge, place %d, verifying or done", after.At, after.State, merge)
			}
			if n := r.count(`select count(*) from step_starts where issue = $1 and role = 'reviewer' and run = 'open'`, issueKey); n != 0 {
				t.Errorf("the reviewer's open runs = %d, want none: the settle ends the over run", n)
			}
		})
	}
}

func TestAHeldTasksReleaseTakesItsMergeBehindARead(t *testing.T) {
	t.Parallel()
	r := heldAtItsMerge(t, false)
	line := r.load(workflow.Event{}).Tasks[0].Line
	merge := int64(len(line))
	r.carry("release-behind-a-read", func(s *workflow.State) { s.Tasks[0].State = workflow.TaskVerifying },
		workflow.Effect{Kind: workflow.EffectReadInputs, Inputs: workflow.ReadInputs{Task: "default", Attempt: 1, Position: 4, Entry: 1}},
		workflow.Effect{Kind: workflow.EffectTakeMerge, Step: workflow.StepRecord{Task: "default", Place: merge, Role: "merger", Claim: line[merge-1].Claim},
			Merge: workflow.PullRequestKey{Repo: "sjawhar/legion", Number: 42}})
	for _, start := range r.starts() {
		if start.Role == claim.RoleMerger {
			t.Fatalf("the outbox holds the merger's start %+v, want none: nobody runs a merge already made", start)
		}
	}
	if task := r.load(workflow.Event{}).Tasks[0]; task.At != merge || task.State != workflow.TaskVerifying && task.State != workflow.TaskDone {
		t.Errorf("the task stands at place %d, %s; want its merge, place %d, verifying or done", task.At, task.State, merge)
	}
}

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
