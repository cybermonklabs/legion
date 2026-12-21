package workflowcore_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// testerFail is the tester's fail of the issue's step at testing under its run of entry 1.
func testerFail(t *testing.T, r *rig) workflow.Report {
	t.Helper()
	r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 1, Task: "test", Given: "test"})
	tester := runOf(t, r.load(workflow.Event{}), string(claim.RoleTester))
	return workflow.Report{Key: "handoff:LEGION-208:7:7:7:tester:testing:default:0:1:c3:fail", Claim: tester.Claim, Role: "tester", Task: "default",
		Generation: 7, Serving: 7, Entry: 1, Commit: "c3", Verdict: workflow.VerdictFail, Summary: "two tests fail", Body: `{"head":"c3"}`,
		Record: "rec-test", Version: 1, Session: "ses-tester"}
}

// A tester's fail that returns the work counts the move back under its pair, as the engine counts
// every move back, and fires the deployment's work-back hook that counts it.
func TestATesterFailCountsItsMoveBackAndFiresTheWorkBackHook(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	report := testerFail(t, r)
	r.apply(report.Key, workflow.NewReport(0, report))
	var counts record.ReturnCounts
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		var err error
		counts, err = record.NewStore().ReturnCounts(ctx, tx, issueKey, 7, "default")
		return err
	})
	if counts.Pass != 1 || counts.BackwardMoves[phase.Pair(phase.Testing, phase.Implementing)] != 1 {
		t.Errorf("the task's counts = %+v, want one pass and one testing-implementing move", counts)
	}
	prompts := payloads[record.HookPrompt](r, record.HookPrompt{}.OutboxKind())
	if len(prompts) != 1 || prompts[0].Hook != "back" || !strings.Contains(prompts[0].Prompt, "Read the failing check first.") {
		t.Errorf("the issue's hook prompts = %+v, want the work-back hook's one", prompts)
	}
}

// countsOf is the counts of returns of the rig's one task at its generation.
func countsOf(r *rig) record.ReturnCounts {
	r.t.Helper()
	var counts record.ReturnCounts
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		var err error
		counts, err = record.NewStore().ReturnCounts(ctx, tx, issueKey, 7, "default")
		return err
	})
	return counts
}

// Like a return on a failed report, a tester's move back from testing to implementing counts
// one pass and one testing-implementing move.
func TestATestersMoveBackCountsOnePassAndItsPair(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	report := testerFail(t, r)
	r.apply("backward:tester", workflow.NewBackward(0, workflow.Backward{Task: "default", Role: string(claim.RoleTester), To: workflow.Implementing,
		Reason: "two tests fail", By: report.Claim, Entry: 1}))
	if counts := countsOf(r); counts.Pass != 1 || counts.BackwardMoves[phase.Pair(phase.Testing, phase.Implementing)] != 1 || len(counts.BackwardMoves) != 1 {
		t.Errorf("the task's counts after the move back = %+v, want one pass and the one testing-implementing move", counts)
	}
}

// A return from testing to the same place counts one pass and its pair, testing-testing, and fires
// the deployment's work-back hook that counts it (phase.SameStepPhases; LEGION 2026-12-21 17:53Z),
// through the engine's one recordPass, as the core's return to an earlier step does.
func TestAReturnToTheSamePlaceCountsItsPairAndFiresTheWorkBackHook(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	r.carry("same-place", func(s *workflow.State) { s.Tasks[0].Pass++ })
	pair := phase.Pair(phase.Testing, phase.Testing)
	if counts := countsOf(r); counts.Pass != 1 || counts.BackwardMoves[pair] != 1 || len(counts.BackwardMoves) != 1 {
		t.Errorf("the task's counts after a return to its own place = %+v, want one pass and the one %s move", counts, pair)
	}
	prompts := payloads[record.HookPrompt](r, record.HookPrompt{}.OutboxKind())
	if len(prompts) != 1 || prompts[0].Hook != "back" || prompts[0].From != phase.Testing || prompts[0].To != phase.Testing {
		t.Errorf("the issue's hook prompts after a return to its own place = %+v, want the work-back hook's one, of %s", prompts, pair)
	}
}

// A tester's pass whose next start an open child holds writes the issue directly into its wait.
func TestAPassAnOpenChildHoldsWritesTheIssueOnceIntoTheWait(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	report := testerFail(t, r)
	report.Key = "handoff:LEGION-208:7:7:7:tester:testing:default:0:1:c3:pass"
	report.Verdict, report.Summary = workflow.VerdictPass, "Both tests pass."
	r.openChild("LEGION-209", "todo")
	r.apply(report.Key, workflow.NewReport(0, report))
	if n := r.count(`select count(*) from issues where key = $1 and phase = 'awaiting_children' and status = 'in_progress'`, issueKey); n != 1 {
		t.Errorf("issues awaiting their children in progress = %d, want 1", n)
	}
	if n := r.count(`select count(*) from outbox where issue = $1 and kind = 'dispatch_status' and payload::text like '%needs_review%'`, issueKey); n != 0 {
		t.Errorf("queued status writes of needs_review = %d, want none: the move goes into the wait, not into reviewing", n)
	}
	s := r.load(workflow.Event{})
	if len(s.Tasks) != 1 || s.Tasks[0].State != workflow.TaskAwaitingChildren ||
		s.ChildrenWait.Owner != "default" || s.ChildrenWait.Start != workflow.Reviewing ||
		!slices.Equal(s.ChildrenWait.Children, []string{"LEGION-209"}) {
		t.Errorf("reloaded tasks = %+v, wait = %+v; want the default task waiting to start review for LEGION-209", s.Tasks, s.ChildrenWait)
	}
	var waits []record.Notice
	for _, notice := range payloads[record.Notice](r, "notice") {
		if notice.Kind == "awaiting-children" {
			waits = append(waits, notice)
		}
	}
	if len(waits) != 1 || waits[0].Role != claim.RoleArchitect || waits[0].Phase != phase.Testing ||
		waits[0].Summary != "Both tests pass." || waits[0].Verdict != "pass" ||
		!strings.Contains(waits[0].Reason, "The default task waits for these open children: LEGION-209 (todo).") {
		t.Errorf("child-wait notices = %+v, want one naming the tester's pass and the open child", waits)
	}
	if starts := r.starts(); len(starts) != 0 {
		t.Errorf("worker starts = %+v, want none while review waits", starts)
	}
	if n := r.count(`select count(*) from outbox where issue = $1
		and (kind = 'phase_ended' or (kind = 'supervise' and payload->>'op' = 'retire_task'))`, issueKey); n != 0 {
		t.Errorf("queued worker stops = %d, want none: the tester completed normally", n)
	}
}
