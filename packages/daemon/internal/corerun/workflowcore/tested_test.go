package workflowcore_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A tester's report taken at the step and head of a report that stands reads the fence through its
// own serial: its step replaces the standing report's row before the move decides. The record holds
// serial 1 and, at c3, the set k1 with no state of k1. The tester's report on serial 1 reaches its
// fence and waits for k1. A second report at the same step and head, on serial 2, which the record
// does not hold, waits for the fence through serial 2.
func TestAReportAtAStandingReportsHeadReadsTheFenceOfItsOwnSerial(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if _, err := records.PutCheckSet(ctx, tx, issueKey, "sjawhar/legion", "c3", []string{"k1"}, 1001); err != nil {
			return err
		}
		return records.PutCheckStateSerial(ctx, tx, issueKey, 1)
	})
	standing := testerFail(t, r)
	standing.Serial, standing.SerialKnown = 1, true
	if told := waitTold(t, workflowEffects(r.apply(standing.Key, workflow.NewReport(0, standing)).Effects)); told.WaitsFor != workflow.WaitsForChecks {
		t.Fatalf("the report on serial 1 waits for %q (%s), want %q: the record holds serial 1 and no state of k1, the case's control",
			told.WaitsFor, told.Why, workflow.WaitsForChecks)
	}

	next := standing
	next.Key, next.Verdict, next.Serial = "handoff:LEGION-208:7:7:7:tester:testing:default:0:1:c3:pass", workflow.VerdictPass, 2
	told := waitTold(t, workflowEffects(r.apply(next.Key, workflow.NewReport(0, next)).Effects))
	if want := "the move waits for Dispatch's check states through serial 2 at c3"; told.WaitsFor != workflow.WaitsForFence || told.Why != want {
		t.Fatalf("the report on serial 2 at the standing report's step and head waits for %q (%s), want %q (%s)",
			told.WaitsFor, told.Why, workflow.WaitsForFence, want)
	}
}

// The loader reads the check states of the task the step reads a report on (workflow.ReportSiteOf).
// A tester's report that names no task and no claim, on a plan of two running tasks, a at its
// implementer's step and b at its tester's, and a task merge that needs both and waits, is read on
// b, the first running task whose step is the tester's. The record holds serial 1 and k1 yes at b's
// tested head hb, so the report passes: b no longer runs at its tester's step, and no bound is
// asked.
func TestAReportNamingNoTaskReadsTheStatesOfTheTaskItIsReadOn(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Admitted, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putContractPlan(ctx, tx, false, contractTask{id: "a", roles: []string{"implementer"}},
			contractTask{id: "b", roles: []string{"tester"}}, contractTask{id: "merge", needs: []string{"a", "b"}, roles: []string{"implementer"}}); err != nil {
			return err
		}
		for _, task := range []string{"a", "b"} {
			if err := standTask(ctx, tx, task, contractStep(1), record.TaskRunning); err != nil {
				return err
			}
		}
		records := record.NewStore()
		if _, err := records.PutCheckSet(ctx, tx, issueKey, "sjawhar/legion", "hb", []string{"k1"}, 1001); err != nil {
			return err
		}
		if _, err := records.PutCheckState(ctx, tx, record.HeldCheckState{Issue: issueKey, Repo: "sjawhar/legion", Head: "hb", Check: "k1",
			State: "yes", Roles: []string{"tester"}, Seq: 1001}); err != nil {
			return err
		}
		return records.PutCheckStateSerial(ctx, tx, issueKey, 1)
	})
	report := workflow.Report{Key: "tester-names-no-task", Role: "tester", Generation: 7, Serving: 7, Commit: "hb",
		Verdict: workflow.VerdictPass, Summary: "tests pass", Body: `{"head":"hb"}`, Record: "rec-b", Version: 1, Session: "ses-tester",
		Serial: 1, SerialKnown: true}
	if site, found := workflow.ReportSiteOf(r.load(workflow.NewReport(0, report)), report); !found || site.Task != 1 {
		t.Fatalf("the step reads the report on task index %d (found %t), want 1, task b: the case's premise", site.Task, found)
	}
	effects := workflowEffects(r.apply(report.Key, workflow.NewReport(0, report)).Effects)
	b := r.load(workflow.Event{}).Tasks[1]
	waited := slices.ContainsFunc(effects, func(e workflow.Effect) bool { return e.Kind == workflow.EffectWaitBound })
	if b.ID != "b" || b.At == 1 && b.State == workflow.TaskRunning || waited {
		t.Fatalf("after the report task %s stands at place %d, %s, with the effects %v; want b past its tester's step on k1 yes at hb, with no bound asked",
			b.ID, b.At, b.State, kindsOf(effects))
	}
}

// waitTold is the one phase-finished notice of effects: the testing move's tell of what it waits for.
func waitTold(t *testing.T, effects []workflow.Effect) workflow.Notice {
	t.Helper()
	var told []workflow.Notice
	for _, effect := range effects {
		if effect.Kind == workflow.EffectNotice && effect.Notice.Kind == workflow.NoticePhaseFinished {
			told = append(told, effect.Notice)
		}
	}
	if len(told) != 1 {
		t.Fatalf("the report emitted the phase-finished notices %+v, want the one that tells the wait; its effects: %+v", told, effects)
	}
	return told[0]
}
