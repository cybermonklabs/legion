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

func rejoinReturnCounts(r *rig) record.ReturnCounts {
	r.t.Helper()
	var counts record.ReturnCounts
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		var err error
		counts, err = record.NewStore().ReturnCounts(ctx, tx, issueKey, 7, "default")
		return err
	})
	return counts
}

func rejoinPlaceOf(t *testing.T, s workflow.State, p workflow.Phase) int64 {
	t.Helper()
	for i, step := range s.Tasks[0].Line {
		if step.Phase == p {
			return int64(i + 1)
		}
	}
	t.Fatalf("task default has no %s step: %+v", p, s.Tasks[0].Line)
	return 0
}

func TestASettleRejoinCountsNoReturnAndFiresNoHook(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing, nil)
	s := r.load(workflow.NewRestart(0))
	test := rejoinPlaceOf(t, s, workflow.Testing)
	pass, attempt := s.Tasks[0].Pass+1, s.Tasks[0].JoinAttempt+1
	r.carry("rejoin", func(s *workflow.State) {
		x := &s.Tasks[0]
		x.At, x.State, x.Wait, x.Pass, x.JoinAttempt = test, workflow.TaskRunning, workflow.WaitJoin, pass, attempt
	}, workflow.Effect{Kind: workflow.EffectJoin, Join: workflow.Join{Task: "default", Attempt: attempt, Role: "tester",
		Place: test, Phase: workflow.Testing, From: workflow.Reviewing}})
	if counts := rejoinReturnCounts(r); counts.Pass != int(pass) || len(counts.BackwardMoves) != 0 {
		t.Errorf("counts = %+v; want pass %d and no move back for a rejoin", counts, pass)
	}
	if prompts := payloads[record.HookPrompt](r, record.HookPrompt{}.OutboxKind()); len(prompts) != 0 {
		t.Errorf("hook prompts = %+v; want none for a rejoin", prompts)
	}
}

func TestAnInputReturnCountsItsMoveBackWithNoEndStepOfItsOwn(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	s := r.load(workflow.NewRestart(0))
	impl, test := rejoinPlaceOf(t, s, workflow.Implementing), rejoinPlaceOf(t, s, workflow.Testing)
	pass := s.Tasks[0].Pass + 1
	tester := s.Tasks[0].Line[test-1].Claim
	r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 1, Task: "test", Given: "test"})
	r.completed(record.PhaseRow{Role: claim.RoleTester, Claim: claim.Token(tester), StepPlace: int(test), Summary: "two tests fail",
		HandoffVersion: 1, Verdict: workflow.VerdictFail})
	entry := int64(1)
	for _, run := range s.Runs {
		if run.Role == "implementer" && run.Entry >= entry {
			entry = run.Entry + 1
		}
	}
	owe := workflow.Owe{Claim: s.Tasks[0].Line[impl-1].Claim, Role: "implementer", Task: "default", Place: impl,
		Phase: workflow.Implementing, Entry: entry, MovedBack: true,
		Report: workflow.Handoff{Version: 1, Role: "tester", Verdict: workflow.VerdictFail, Summary: "two tests fail"}}
	r.carry("input return", func(s *workflow.State) {
		x := &s.Tasks[0]
		x.At, x.State, x.Wait, x.Pass = impl, workflow.TaskRunning, "", pass
	}, workflow.Effect{Kind: workflow.EffectOweTask, Owe: owe}, opens(owe))
	if counts := rejoinReturnCounts(r); counts.Pass != int(pass) || counts.BackwardMoves[phase.Pair(phase.Testing, phase.Implementing)] != 1 {
		t.Errorf("counts = %+v; want pass %d and one testing-to-implementing move", counts, pass)
	}
	if prompts := payloads[record.HookPrompt](r, record.HookPrompt{}.OutboxKind()); len(prompts) != 1 || prompts[0].Hook != "back" {
		t.Errorf("hook prompts = %+v; want one work-back hook", prompts)
	}
}

func TestAReturnTheSettleRejoinsCountsOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing, nil)
	r.seedEntry(claim.RoleReviewer, record.RunEntry{Entry: 1, Task: "review", Given: "review"})
	s := r.load(workflow.NewRestart(0))
	test, review := rejoinPlaceOf(t, s, workflow.Testing), rejoinPlaceOf(t, s, workflow.Reviewing)
	pass, attempt := s.Tasks[0].Pass+2, s.Tasks[0].JoinAttempt+1
	r.carry("return then rejoin", func(s *workflow.State) {
		x := &s.Tasks[0]
		x.At, x.State, x.Wait, x.Pass, x.JoinAttempt = test, workflow.TaskRunning, workflow.WaitJoin, pass, attempt
	}, workflow.Effect{Kind: workflow.EffectEndStep, Step: workflow.StepRecord{Task: "default", Place: review, Role: "reviewer",
		Entry: 1, Result: workflow.ResultFailed, ReturnedTo: review}},
		workflow.Effect{Kind: workflow.EffectJoin, Join: workflow.Join{Task: "default", Attempt: attempt, Role: "tester",
			Place: test, Phase: workflow.Testing, From: workflow.Reviewing}})
	if counts := rejoinReturnCounts(r); counts.Pass != int(pass) || counts.BackwardMoves[phase.Pair(phase.Reviewing, phase.Testing)] != 1 {
		t.Errorf("counts = %+v; want pass %d and one reviewing-to-testing move", counts, pass)
	}
	if prompts := payloads[record.HookPrompt](r, record.HookPrompt{}.OutboxKind()); len(prompts) != 1 || prompts[0].Hook != "back" {
		t.Errorf("hook prompts = %+v; want one work-back hook", prompts)
	}
}
