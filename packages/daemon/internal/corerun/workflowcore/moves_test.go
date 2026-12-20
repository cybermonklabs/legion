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
