package workflowcore_test

import (
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
	delivered := false
	for _, o := range open.Owed {
		if o.Auxiliary && o.Task == "t" && o.Entry == 6 {
			r.apply("extra-at-ht-delivered", workflow.NewDelivered(ms(epoch), o.Effect))
			delivered = true
			break
		}
	}
	if !delivered {
		t.Fatalf("the open extra run has no delivery obligation: %+v", open.Owed)
	}
	r.apply("extra-at-ht-worker-lost", workflow.NewWorkerLost(ms(epoch), workflow.WorkerLost{Claim: worker, Role: workflow.Tester}))
	starts = r.starts()
	if len(starts) == 0 {
		t.Fatal("the lost extra worker received no queued start")
	}
	resent := starts[len(starts)-1]
	if !resent.Auxiliary || !resent.ResendEntry || resent.PlanTask != "t" || resent.Entry != 6 || resent.Task != start.Task ||
		resent.OwedEffect == start.OwedEffect {
		t.Fatalf("the lost worker must get the same extra entry and task with a new delivery obligation: %+v", resent)
	}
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

func TestAnAuxiliaryFailureCarriesItsReportWhenARefusedStartIsHandedBack(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Admitted, nil)
	records := record.NewStore()
	const generation = 7
	const model = "offered-model"
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: issueKey, Generation: generation, Version: 1, Source: record.PlanSourceDefault, GivenAt: epoch.Add(-time.Hour)}
		tasks := []record.PlanTask{
			{Issue: issueKey, Generation: generation, Task: "m", PlanVersion: 1, Needs: []string{"t"}, State: record.TaskWaiting},
			{Issue: issueKey, Generation: generation, Task: "t", PlanVersion: 1, State: record.TaskWaiting},
		}
		steps := []record.PlanStep{
			{Issue: issueKey, Generation: generation, Task: "m", Position: 1, Role: "implementer", Type: plan.TypeImplementation},
			{Issue: issueKey, Generation: generation, Task: "t", Position: 1, Role: "builder", Type: plan.TypeImplementation},
			{Issue: issueKey, Generation: generation, Task: "t", Position: 2, Role: "tester", Type: plan.TypeTesting},
		}
		if err := records.PutPlan(ctx, tx, version, tasks, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		if err := records.PutPlanRoles(ctx, tx, issueKey, generation, 1, []record.PlanRole{{
			Issue: issueKey, Generation: generation, Role: "builder", PlanVersion: 1, Type: plan.TypeImplementation,
			Model: model, Prompt: "Implement the change.",
		}}); err != nil {
			return err
		}
		if err := records.MarkRunStarted(ctx, tx, issueKey, generation, issueKey, epoch.Add(-time.Hour), true); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "m", contractStep(1), record.TaskRunning); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "t", contractStep(2), record.TaskDone); err != nil {
			return err
		}
		return records.SetPassedHead(ctx, tx, issueKey, generation, "t", "ht")
	})

	token, err := claim.NewToken("legion", issueKey, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	read := &workflow.AuxiliaryRead{Head: "ht", Inputs: []workflow.Input{{Key: "t", Head: "ht"}}}
	r.apply("extra-attestation", workflow.NewAwaitAgent(ms(epoch), workflow.Owe{Task: "t", Place: 2, Phase: workflow.Testing,
		Role: workflow.Tester, Claim: string(token), AuxiliaryRead: read}))
	starts := r.starts()
	if len(starts) != 1 || !starts[0].Auxiliary || starts[0].Entry < 1 {
		t.Fatalf("want the exact extra tester entry, got %+v", starts)
	}
	entry := starts[0].Entry
	r.apply("extra-attestation-failed", workflow.NewReport(ms(epoch), workflow.Report{
		Key: "extra-failure", Task: "t", Claim: string(token), Role: workflow.Tester, Entry: entry, Serving: generation,
		Generation: generation, Commit: "ht", Verdict: workflow.VerdictFail, FailedTasks: []string{"t"},
		Record: "extra-failure-report", Version: 4, Body: `{"summary":"extra-only evidence"}`,
		Read: workflow.AttestationRead{Task: "t", Position: 2, Entry: entry, Head: read.Head, Inputs: read.Inputs},
	}))
	refused := r.load(workflow.Event{})
	owed := false
	for _, o := range refused.Owed {
		owed = owed || o.Task == "t" && o.Role == "builder"
	}
	if !owed || len(r.starts()) != 1 {
		t.Fatalf("the unlisted builder must be owed but not started: owed=%+v starts=%+v", refused.Owed, r.starts())
	}

	flow := engine.New(records, engine.Config{Project: "LEGION", Clock: func() time.Time { return epoch },
		Deployment: plan.Deployment{Models: []string{model}}}, slog.New(slog.DiscardHandler), workflowtest.Core)
	adapter := workflowcore.New(records, flow)
	events := workflowcore.NewEvents(workflowcore.Runner(r.facts, adapter).WithClock(r.clock), adapter)
	r.transact(func(ctx context.Context, tx pgx.Tx) error {
		return events.HandBack(flow.OpenFact(ctx), tx, issueKey)
	})
	starts = r.starts()
	if len(starts) != 2 || starts[1].Role != "builder" || starts[1].PlanTask != "t" || !strings.Contains(starts[1].Task, "extra-only evidence") {
		t.Fatalf("the returned worker's saved start lost the extra failure report: %+v", starts)
	}
}
