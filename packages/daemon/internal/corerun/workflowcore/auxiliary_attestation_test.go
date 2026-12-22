package workflowcore_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAnAuxiliaryRunKeepsTheOriginalTaskAndReportAcrossLoads(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Admitted, nil)
	records := record.NewStore()
	const generation = 7
	const place = 2
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putContractPlan(ctx, tx, true,
			contractTask{id: "b", roles: []string{"implementer"}},
			contractTask{id: "m", needs: []string{"t"}, roles: []string{"implementer"}},
			contractTask{id: "t", roles: []string{"implementer", "tester"}}); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "t", contractStep(place), record.TaskDone); err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, issueKey, generation, "t", "ht"); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "m", contractStep(1), record.TaskRunning); err != nil {
			return err
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleTester,
			StepTask: "t", StepPlace: place, HandoffCommit: "ht", HandoffRecord: "ordinary-report", CompletedAt: epoch.Add(-time.Minute)})
	})
	var worker string
	for _, task := range r.load(workflow.Event{}).Tasks {
		if task.ID == "t" && len(task.Line) >= place && task.Line[place-1].Role == workflow.Tester {
			worker = task.Line[place-1].Claim
		}
	}
	if worker == "" {
		t.Fatal("the loaded task t has no tester claim")
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Plan(ctx, tx, issueKey, generation)
		if err != nil {
			return err
		}
		tester, found := stored.TaskOf("t")
		if !found {
			t.Fatal("the fixture has no task t")
		}
		old, err := records.StartRun(ctx, tx, tester.ID, contractStep(place), record.RunStart{
			Claim: claim.Token(worker), StartedAt: epoch.Add(-time.Minute),
			Entry:  record.RunEntry{Entry: 5, Task: "ordinary work", Given: "ordinary work"},
			Record: func(record.StepRef) record.StepRecord { return record.StepRecord{} },
		})
		if err != nil {
			return err
		}
		_, _, err = records.EndRun(ctx, tx, old.Ref, "ht")
		return err
	})
	before := r.load(workflow.Event{})
	if len(before.OpenRuns) != 0 {
		t.Fatalf("the fixture must start with no open runs: %+v", before.OpenRuns)
	}
	read := &workflow.AuxiliaryRead{Head: "ht", Inputs: []workflow.Input{{Key: "t", Head: "ht"}}}
	asked := workflow.NewAwaitAgent(ms(epoch), workflow.Owe{Task: "t", Place: place, Phase: workflow.Testing,
		Role: workflow.Tester, Claim: worker, AuxiliaryRead: read})
	r.apply("extra-at-ht", asked)
	starts := r.starts()
	if len(starts) != 1 {
		t.Fatalf("want one queued start, got %d: %+v", len(starts), starts)
	}
	start := starts[0]
	if start.PlanTask != "t" || start.Role != claim.RoleTester || start.Entry != 6 || !start.Auxiliary {
		t.Fatalf("want the extra tester start of t at fresh entry 6, got %s/%s/%d (extra %t)", start.PlanTask, start.Role, start.Entry, start.Auxiliary)
	}
	runClaim, err := start.ClaimOf("legion", issueKey)
	if err != nil || string(runClaim) != worker {
		t.Fatalf("the queued start names claim %q (resolved %q), want t's claim %q: %v", start.Claim, runClaim, worker, err)
	}
	open := r.load(workflow.Event{})
	if !reflect.DeepEqual(before.Tasks, open.Tasks) || !reflect.DeepEqual(before.Rows, open.Rows) || len(open.OpenRuns) != 1 ||
		!open.OpenRuns[0].Auxiliary || open.OpenRuns[0].Entry != 6 {
		t.Fatalf("starting the extra step changed standing or lost its open run: %s runs=%+v", describeTasks(open), open.OpenRuns)
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		ordinary, found, err := records.LatestRun(ctx, tx, issueKey, contractStep(place).StepPlace("t"))
		if err != nil {
			return err
		}
		if !found || ordinary.Entry.Entry != 5 || ordinary.AuxiliaryRead != nil {
			t.Fatalf("ordinary lookup borrowed T's latest extra entry: %+v (found %t)", ordinary, found)
		}
		return nil
	})
	const recorded = "extra-report"
	r.apply("extra-at-ht-complete", workflow.NewReport(ms(epoch), workflow.Report{Key: "extra-report", Task: "t", Claim: worker,
		Role: workflow.Tester, Entry: 6, Serving: generation, Generation: generation, Commit: "ht", Verdict: workflow.VerdictPass, Record: recorded,
		Read: workflow.AttestationRead{Task: "t", Position: place, Entry: 6, Head: read.Head, Inputs: read.Inputs}}))
	after := r.load(workflow.Event{})
	if !reflect.DeepEqual(before.Tasks, after.Tasks) || !reflect.DeepEqual(before.Rows, after.Rows) || len(after.OpenRuns) != 0 || len(after.Evidence) != 1 ||
		after.Evidence[0].Entry != 6 || after.Evidence[0].SourceHead != "ht" || after.Evidence[0].Report != recorded {
		t.Fatalf("exact report was not taken independently: tasks=%s runs=%+v evidence=%+v", describeTasks(after), after.OpenRuns, after.Evidence)
	}
}
