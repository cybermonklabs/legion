package workflowcore_test

import (
	"context"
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
	tester := runOf(t, r.load(workflow.NewRestart(0)), string(claim.RoleTester))
	return workflow.Report{Key: "handoff:LEGION-208:7:7:7:tester:testing:default:0:1:c3:fail", Claim: tester.Claim, Role: "tester", Task: "default",
		Generation: 7, Serving: 7, Entry: 1, Commit: "c3", Verdict: workflow.VerdictFail, Summary: "two tests fail", Body: `{"head":"c3"}`,
		Write: workflow.WriteWritten, Record: "rec-test", Version: 1, Session: "ses-tester"}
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

// G5: a move back (the workflow core's backward, INFRA-3570 S6) is counted once, under its pair,
// as a fail's return is: the tester's own move back from testing to implementing records one pass
// and one testing-implementing move.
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

// G5: a return to the place the task stands at is a return all the same (LEGION's Q8 of
// INFRA-3570 S6): a rise of the task's count of returns at the same place records one pass, and,
// as main's engine counts a return into the phase it leaves (#9982: no hook can name that move,
// phase.IsMovePair), no pair and no work-back hook. Before, such a return failed its fact: the hook
// prompt of the pair testing-testing is no move the outbox takes.
func TestAReturnToTheSamePlaceCountsItsPass(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	r.carry("same-place", func(s *workflow.State) { s.Tasks[0].Pass++ })
	if counts := countsOf(r); counts.Pass != 1 || len(counts.BackwardMoves) != 0 {
		t.Errorf("the task's counts after a return to its own place = %+v, want one pass and no pair", counts)
	}
	if prompts := payloads[record.HookPrompt](r, record.HookPrompt{}.OutboxKind()); len(prompts) != 0 {
		t.Errorf("the issue's hook prompts after a return to its own place = %+v, want none", prompts)
	}
}

// A tester's pass whose start an open child holds writes the issue once, into its wait on the
// children, with that wait's status, and tells the tester that its phase ended nothing: the engine
// wrote the move into awaiting_children as one move.
func TestAPassAnOpenChildHoldsWritesTheIssueOnceIntoTheWait(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	report := testerFail(t, r)
	report.Key, report.Verdict = "handoff:LEGION-208:7:7:7:tester:testing:default:0:1:c3:pass", workflow.VerdictPass
	r.openChild("LEGION-209", "todo")
	r.apply(report.Key, workflow.NewReport(0, report))
	if n := r.count(`select count(*) from issues where key = $1 and phase = 'awaiting_children' and status = 'in_progress'`, issueKey); n != 1 {
		t.Errorf("issues awaiting their children in progress = %d, want 1", n)
	}
	if n := r.count(`select count(*) from outbox where issue = $1 and kind = 'dispatch_status' and payload::text like '%needs_review%'`, issueKey); n != 0 {
		t.Errorf("queued status writes of needs_review = %d, want none: the move goes into the wait, not into reviewing", n)
	}
	if ended := payloads[record.PhaseEnded](r, record.PhaseEnded{}.OutboxKind()); len(ended) != 0 {
		t.Errorf("phase-ended messages = %+v, want none: the tester completed its own phase", ended)
	}
}
