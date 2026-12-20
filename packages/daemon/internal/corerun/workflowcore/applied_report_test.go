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

// The start the core owes on the report its step applied reads that report where the core read it,
// so it starts even where the step cleared the row it completed from it (a task returned to the step
// it stands at, a failure with no earlier implementation step), and the record holds no completion
// of it: the owe is the core's decision to carry the report. A report the step did not apply (one the
// core holds from another step) is carried by no row of the record and of no step's report, and a
// start on it is refused; a report the core refuses is carried by no owe. In none of the three does
// the record gain a completion the core did not make.
//
// The faults it catches: a carrier that reads only the record's rows (the first case fails on "the
// record holds no completed row of that report", the completion route's 500 FACT_APPLY_FAILED), and
// one that rebuilds a completion for any report the step saw (the second case starts where it must
// be refused).
func TestAStartOnTheReportItsStepAppliedReadsItWhereTheCoreReadIt(t *testing.T) {
	t.Parallel()
	// setup is task default at its testing step, the tester's run of entry 1 there, its report
	// failing, and the owe of the tester's step again, one pass on, carrying that report.
	setup := func(t *testing.T) (*rig, workflow.Report, workflow.Owe, workflow.Effect) {
		t.Helper()
		r := newRig(t, phase.Testing, nil)
		r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 1, Task: "test", Given: "test"})
		task := r.load(workflow.Event{}).Tasks[0]
		at := task.At
		step := task.Line[at-1]
		if step.Role != string(claim.RoleTester) {
			t.Fatalf("the fixture is wrong, not the carrier: task default stands at place %d, %s's, want the tester's", at, step.Role)
		}
		report := workflow.Report{Key: "tester-fail", Claim: step.Claim, Role: step.Role, Task: "default", Entry: 1, Commit: "c3",
			Verdict: workflow.VerdictFail, Summary: "tests fail", Session: "ses-tester"}
		owe := workflow.Owe{Claim: step.Claim, Role: step.Role, Task: "default", Place: at, Phase: step.Phase, Entry: 2, MovedBack: true,
			Report: workflow.Handoff{Role: report.Role, Session: report.Session, Head: report.Commit, Verdict: report.Verdict,
				Summary: report.Summary}}
		end := workflow.Effect{Kind: workflow.EffectEndStep, Step: workflow.StepRecord{Task: "default", Place: at, Role: step.Role, Entry: 1,
			Result: workflow.ResultFailed, ReturnedTo: at, Commit: report.Commit}}
		return r, report, owe, end
	}
	completedTester := func(r *rig) int {
		n := 0
		for _, row := range r.load(workflow.Event{}).Rows {
			if row.Role == string(claim.RoleTester) && row.Completed != 0 {
				n++
			}
		}
		return n
	}
	testerStarts := func(r *rig) int {
		n := 0
		for _, start := range r.starts() {
			if start.Op == "start" && start.Role == claim.RoleTester {
				n++
			}
		}
		return n
	}

	t.Run("an owe carrying the report the step applied starts on it", func(t *testing.T) {
		r, report, owe, end := setup(t)
		before := testerStarts(r)
		_, err := r.scripted(func(s *workflow.State) { s.Tasks[0].Pass++ },
			workflow.Effect{Kind: workflow.EffectOweTask, Owe: owe}, opens(owe), end).
			Apply(t.Context(), issueKey, report.Key, workflowcore.Event(issueKey, workflow.NewReport(0, report)))
		if err != nil {
			t.Fatalf("the start owed on the tester's applied report: %v", err)
		}
		if n := testerStarts(r); n != before+1 {
			t.Errorf("the outbox holds %d tester starts after the apply, want %d: the start on the applied report", n, before+1)
		}
		if n := completedTester(r); n != 0 {
			t.Errorf("the record holds %d completed tester rows, want 0: the carrier writes no completion the core did not keep", n)
		}
	})

	t.Run("an owe carrying a report the step did not apply is refused", func(t *testing.T) {
		r, report, owe, end := setup(t)
		// The step applies another report of the tester's; the owe carries the first, which the
		// record does not hold, as a report the core holds from another step would be.
		other := report
		other.Key, other.Commit, other.Summary = "tester-other", "c4", "tests fail again"
		_, err := r.scripted(func(s *workflow.State) { s.Tasks[0].Pass++ },
			workflow.Effect{Kind: workflow.EffectOweTask, Owe: owe}, opens(owe), end).
			Apply(t.Context(), issueKey, other.Key, workflowcore.Event(issueKey, workflow.NewReport(0, other)))
		if err == nil || !strings.Contains(err.Error(), "holds no completed row of that report") {
			t.Fatalf("the start on a report this step did not apply answered %v, want it refused: the record holds no completion of it", err)
		}
		if n := completedTester(r); n != 0 {
			t.Errorf("the record holds %d completed tester rows, want 0", n)
		}
	})

	t.Run("a refused report leaves no completed row", func(t *testing.T) {
		r, report, _, _ := setup(t)
		before := testerStarts(r)
		refusal := workflow.Effect{Kind: workflow.EffectRefuse, Refuse: workflow.Refusal{Status: 409, Code: "HANDOFF_STALE_ENTRY", Words: "behind"}}
		result, err := r.scripted(nil, refusal).
			Apply(t.Context(), issueKey, report.Key, workflowcore.Event(issueKey, workflow.NewReport(0, report)))
		if err != nil {
			t.Fatalf("the refused report: %v", err)
		}
		if answer := workflowcore.AnswerOf(result); answer.Refusal == nil || answer.Refusal.Code != "HANDOFF_STALE_ENTRY" {
			t.Fatalf("the refused report answered %+v, want its refusal", answer)
		}
		if n := completedTester(r); n != 0 {
			t.Errorf("the record holds %d completed tester rows after a refused report, want 0", n)
		}
		if n := testerStarts(r); n != before {
			t.Errorf("the outbox holds %d tester starts after a refused report, want %d: nothing starts", n, before)
		}
	})
}
