package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// convertRig is the rig of an issue whose one task, default, stands running at its merge with
// nothing owed there and no run of it there open: the row of a task an earlier release held for its
// children at its merge, once the boot wrote it running again, with its own pull request pr. It
// fails the test where the load gives anything else, since the case would then prove nothing.
func convertRig(t *testing.T, pr record.PullRequest) (*rig, int64) {
	t.Helper()
	r := newRig(t, phase.Merging, nil)
	r.seedPullRequest(pr)
	// The seed at merging opens the merger's run of no entry, as a merge under way has; a task held
	// for its children at its merge was held before its merger started, so no run of it is open.
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update step_starts set run = 'ended' where issue = $1 and role = 'merger' and run = 'open'`, issueKey)
		return err
	})
	s := r.load(workflow.Event{})
	task := s.Tasks[0]
	merge := task.At
	if task.State != workflow.TaskRunning || task.Wait != "" || merge < 1 || merge > int64(len(task.Line)) ||
		task.Line[merge-1].Phase != workflow.Merging || s.CloseHeld || s.OutOfWorkflow {
		t.Fatalf("the rig loads task %+v, close held %t, out of the workflow %t; want it running at its merge, waiting for nothing, the close free: this case proves nothing",
			task, s.CloseHeld, s.OutOfWorkflow)
	}
	for _, o := range s.Owed {
		if o.Task == task.ID && o.Place == merge {
			t.Fatalf("the rig owes %+v at the merge already: this case proves nothing", o)
		}
	}
	for _, run := range s.OpenRuns {
		if run.Task == task.ID && run.Place == merge && run.Generation == s.Generation {
			t.Fatalf("the rig holds the merge's run %+v open already: this case proves nothing", run)
		}
	}
	return r, merge
}

// The boot's conversion of a task an earlier release held for its children at its merge starts its
// merger once: the conversion owes the merger's start as a live move into the merge does, the start
// carrier opens its run and queues the merger's start, and the same conversion at the next boot
// finds that start owed and changes nothing.
//
// The fault it catches is the boot that leaves such a task as it stands: before the event existed, the
// core read the kind as no event of its own and answered nothing, so no merger ever started (the
// seeded deploy's red baseline: 0 merger starts after two facts). The second conversion is the
// control for a duplicate start.
func TestTheBootsConversionOfAMergeHeldForItsChildrenStartsItsMergerOnce(t *testing.T) {
	t.Parallel()
	r, merge := convertRig(t, record.PullRequest{State: record.PullRequestOpen, HeadSHA: "h1"})
	r.apply("convert-1", workflow.Event{Kind: workflow.EventKind("convert_legacy_merge"), At: ms(epoch),
		Starting: workflow.StartPlace{Task: "default", Place: merge}})
	mergers := 0
	for _, start := range r.starts() {
		if start.Role == claim.RoleMerger {
			mergers++
		}
	}
	if mergers != 1 {
		t.Fatalf("the outbox holds %d merger starts after the conversion, want 1", mergers)
	}
	after := r.load(workflow.Event{})
	owed := 0
	for _, o := range after.Owed {
		if o.Task == "default" && o.Place == merge {
			owed++
		}
	}
	if owed != 1 {
		t.Errorf("the core owes %d starts at the merge after the conversion, want 1: %+v", owed, after.Owed)
	}
	r.apply("convert-2", workflow.NewConvertLegacyMerge(ms(epoch), "default", merge))
	again := 0
	for _, start := range r.starts() {
		if start.Role == claim.RoleMerger {
			again++
		}
	}
	if again != 1 {
		t.Errorf("the outbox holds %d merger starts after a second conversion, want still 1", again)
	}
}

// The boot's conversion of a task held for its children at its merge whose own pull request already
// merged to main takes that merge, as a live move into the merge does: the step stands the task in
// verifying at the place it already held (workflow's takeMerge), Save leaves that move to the take's
// carrier (deferMove), and the carrier enters the merge through the engine's own move
// (Engine.EnterStep), which writes the merge step whole and starts no merger.
//
// The fault it catches is Save writing a move into verifying at the same place itself: the take then
// finds no move left to it and the apply fails ("the step moved the task into its merge place in no
// move Save left", Core.takeMerge). TestAMergeAlreadyMadeIsTakenBehindACarrierThatRunsTheQueuedStarts
// is the live move into the merge, from another place, which Save already leaves to the take.
func TestTheBootsConversionOfAMergeAlreadyMadeTakesIt(t *testing.T) {
	t.Parallel()
	r, merge := convertRig(t, record.PullRequest{State: record.PullRequestMerged, HeadSHA: "m1"})
	if task := r.load(workflow.Event{}).Tasks[0]; task.PullState != workflow.PullRequestMerged || task.PullMergedIntoIssueBase {
		t.Fatalf("the rig loads the task's own pull request as %q, into the issue base %t; want it merged to main: this case proves nothing",
			task.PullState, task.PullMergedIntoIssueBase)
	}
	r.apply("convert-taken", workflow.NewConvertLegacyMerge(ms(epoch), "default", merge))
	for _, start := range r.starts() {
		if start.Role == claim.RoleMerger {
			t.Fatalf("the outbox holds the merger's start %+v, want none: nobody runs a merge already made", start)
		}
	}
	if task := r.load(workflow.Event{}).Tasks[0]; task.At != merge || task.State != workflow.TaskVerifying && task.State != workflow.TaskDone {
		t.Errorf("the task stands at place %d, %s; want its merge, place %d, verifying or done", task.At, task.State, merge)
	}
}
