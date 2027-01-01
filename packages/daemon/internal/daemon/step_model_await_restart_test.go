package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stream"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestAnEndedStepCountsAStoredFinalWithoutDiscovery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		atBoot  bool
		inexact bool
	}{
		{name: "boot after the final commit", atBoot: true},
		{name: "sweep after the final commit"},
		{name: "boot leaves an inexact final unknown", atBoot: true, inexact: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkStoredFinalWithoutDiscovery(t, tc.atBoot, tc.inexact)
		})
	}
}

func checkStoredFinalWithoutDiscovery(t *testing.T, atBoot, inexact bool) {
	t.Helper()
	ctx := t.Context()
	r := newPauseDaemonRig(t, nil)
	pool, records := r.st.Pool(), r.records
	pool.UseProject(r.cfg.Project)

	issue := r.root(r.issue(1), phase.Planning)
	issue.HandedOver = false
	issue.LastDispatchSeq = 1
	planner := r.running(issue.Key, claim.RolePlanner, supervise.StateWorking)
	planner.Generation = 2
	planner.Locator.Sandbox.Generation = 2
	planner.Locator.Incarnation = runtime.SandboxIncarnation(planner.Locator.Sandbox.PodUID, 2)
	key := record.LaunchKey{Claim: planner.Token, Generation: 2}
	const model = "fixture/planner"
	start := record.LaunchRead{Totals: shimwire.Totals{
		Read: 1, SetModel: model, Counts: []shimwire.ModelCount{{Model: model, Calls: 1}},
	}}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
			return err
		}
		steps := slices.Clone(record.TodaysSteps)
		for i := range steps {
			steps[i].Issue, steps[i].Generation = issue.Key, issue.Generation
		}
		plan := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Source: record.PlanSourceDefault, GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: "default", BlockText: "The project's default steps.",
			StepsByDefault: true, State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}
		if err := records.PutPlan(ctx, tx, plan, []record.PlanTask{task}, steps); err != nil {
			return err
		}
		id, err := recordtest.TaskOf(ctx, tx, records, issue.Key, issue.Generation, task.Task)
		if err != nil {
			return err
		}
		_, err = records.AssignTaskBranch(ctx, tx, id)
		return err
	}); err != nil {
		t.Fatalf("keep the planner's issue and default plan: %v", err)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, issue.Key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the issue tree: %v", err)
	}
	if _, err := r.st.PutClaim(ctx, planner); err != nil {
		t.Fatalf("keep the live planner at generation 2: %v", err)
	}

	oldCtx, stopDiscovery := context.WithCancel(ctx)
	defer stopDiscovery()
	log := quietLogger()
	oldSupervisor := newSupervisor(oldCtx, r.st, r.project, r.cfg.Project, r.cfg.StateDir, log)
	oldRuntime := &workflowRuntime{log: log}
	oldRuntime.outboxWake.Store(&outbox{supervisor: oldSupervisor})
	discovering, discoveryStopped := make(chan struct{}), make(chan struct{})
	registered := make(chan record.LaunchKey, 1)
	holdDiscovery := false
	engine := workflow.New(records, workflow.Config{
		Project: r.cfg.Project, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		ReadTotals: func(issue string, _ workflow.FactAgents) *workflow.FactTotals {
			if !holdDiscovery {
				start.At = time.Now().UTC()
				return &workflow.FactTotals{Boundary: start.At, Snapshot: func() (workflow.FactReads, workflow.FactPendingFinals) {
					return workflow.FactReads{key: start}, nil
				}}
			}
			sample := oldRuntime.collectFactTotals(issue, func(context.Context) ([]claim.Token, error) {
				close(discovering)
				<-oldCtx.Done()
				close(discoveryStopped)
				return nil, oldCtx.Err()
			})
			afterRead := sample.AfterRead
			sample.AfterRead = func(key record.LaunchKey, use func(context.Context, *record.LaunchRead)) {
				afterRead(key, use)
				registered <- key
			}
			return sample
		},
	}, log, workflowtest.Core)

	result, err := intake.ApplyFact(ctx, pool, "test", "start-await-read-planner", intake.ClaimReady{
		Issue: issue.Key, Role: claim.RolePlanner, Launch: key.Generation,
	}, startRetainedModelStep{Engine: engine, issue: issue})
	if err != nil || result.Refusal != nil || result.Unspent || result.Duplicate {
		t.Fatalf("start the planner's run: result %+v, error %v", result, err)
	}
	run, err := store.ReadOnly(ctx, pool, "read the planner's retained run", func(ctx context.Context, tx pgx.Tx) (record.Run, error) {
		run, _, err := records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, planner.Token)
		return run, err
	})
	if err != nil || run.Kept.ID == "" || run.Mark != record.RunOpen || run.StartTotals == nil ||
		run.StartTotals.Generation != 2 || run.StartTotals.Read == nil || run.StartTotals.Read.Totals.Read != 1 ||
		!slices.Equal(run.StartTotals.Read.Totals.Counts, start.Totals.Counts) {
		t.Fatalf("the original open run should have one start call on generation 2: run %+v, error %v", run, err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.KeepRead(ctx, tx, key, start)
	}); err != nil {
		t.Fatalf("keep the planner's start sample: %v", err)
	}

	holdDiscovery = true
	stableSince := time.Now().UTC()
	result, err = complete(t, ctx, pool, "end-await-read-planner", intake.HandoffComplete{
		Issue: issue.Key, Generation: issue.Generation, Role: claim.RolePlanner, Claim: planner.Token, Entry: run.Entry.Entry,
		Summary: "Planned.", HandoffRecord: "planner-report", HandoffVersion: 1, Session: planner.Session,
	}, engine)
	if err != nil || result.Refusal != nil || result.Unspent || result.Duplicate {
		t.Fatalf("end the planner's run while discovery is held: result %+v, error %v", result, err)
	}
	testwait.Receive(t, "the end sample to wait in discovery", discovering)
	if got := testwait.Receive(t, "the ending run to register its deferred read", registered); got != key {
		t.Fatalf("the deferred read was registered for %+v, want %+v", got, key)
	}

	readPending := func() record.LateCount {
		t.Helper()
		var count record.LateCount
		var awaits []int64
		if err := pool.QueryRow(ctx, `select count, awaits from step_late_counts where project = $1 and issue = $2 and id = $3 and agent = $4`,
			r.cfg.Project, issue.Key, run.Kept.ID, string(key.Claim)).Scan(&count, &awaits); err != nil {
			t.Fatalf("read the still-pending end of run %s: %v", run.Kept.ID, err)
		}
		if count.Record.Generation != issue.Generation || count.Starts != run.Ref.Starts() || count.StartGeneration != 0 ||
			count.AwaitRead == nil || *count.AwaitRead != (record.AwaitedEnd{Span: 0, Generation: 2}) ||
			len(count.Awaits) != 0 || len(awaits) != 0 || len(count.Spans) != 1 || count.Spans[0].Start == nil ||
			count.Spans[0].End != nil || count.Spans[0].Start.Read != 1 || !slices.Equal(count.Spans[0].Start.Counts, start.Totals.Counts) ||
			!count.StartReadAt.Equal(start.At) || count.EndBoundary.Before(stableSince) {
			t.Fatalf("pending count of run %s = %+v, indexed awaits = %v, want only AwaitRead for launch 2 with one start call", run.Kept.ID, count, awaits)
		}
		return count
	}
	readWrites := func() []record.StepRecord {
		t.Helper()
		rows, err := pool.Query(ctx, `select payload from outbox where issue = $1 and kind = 'step_record' and payload->>'id' = $2 order by id`,
			issue.Key, run.Kept.ID)
		if err != nil {
			t.Fatalf("read outbox writes for run %s: %v", run.Kept.ID, err)
		}
		writes, err := pgx.CollectRows(rows, pgx.RowTo[record.StepRecord])
		if err != nil {
			t.Fatalf("decode outbox writes for run %s: %v", run.Kept.ID, err)
		}
		return writes
	}
	readPending()
	gotBefore := readWrites()
	if len(gotBefore) != 2 || gotBefore[0].StartedAt == nil || gotBefore[1].EndedAt == nil || gotBefore[1].Answers != nil {
		t.Fatalf("writes before the final = %+v, want start and end with unknown answers", gotBefore)
	}

	final := stream.FinalTotals{Claim: key.Claim, Generation: key.Generation, ObservedAt: time.Now().UTC(), StableSince: stableSince,
		Totals: shimwire.Totals{Read: 3, SetModel: model, Counts: []shimwire.ModelCount{{Model: model, Calls: 3}}}}
	if inexact {
		final.StableSince = time.Time{}
	}
	read := record.LaunchRead{Totals: final.Totals, At: final.ObservedAt, StableSince: final.StableSince}
	s := &supervision{supervisor: oldSupervisor, log: log, finalKept: engine.CountLateFinal}
	if !s.writeFinal(final, key, read, "", oldSupervisor.finals.begin(key, read)) {
		t.Fatal("the original planner's final did not commit")
	}
	if atBoot {
		stopDiscovery()
		testwait.Receive(t, "the old discovery to stop without finding the planner", discoveryStopped)
	}
	pending := readPending()
	var kept record.LaunchRead
	if err := pool.QueryRow(ctx, `select final from claim_launches where claim = $1 and generation = 2`, string(key.Claim)).Scan(&kept); err != nil {
		t.Fatalf("read the durable final for the original generation 2: %v", err)
	}
	if kept.Totals.Read != 3 || !slices.Equal(kept.Totals.Counts, final.Totals.Counts) ||
		!kept.At.After(pending.EndBoundary) || kept.FinalCovers(pending.EndBoundary) == inexact {
		t.Fatalf("generation 2 final = %+v, want a later read of three calls with boundary coverage %t at %s",
			kept, !inexact, pending.EndBoundary)
	}
	if writes := readWrites(); len(writes) != 2 || writes[1].Answers != nil {
		t.Fatalf("writes after storing the final and before settlement = %+v, want start and end with unknown answers", writes)
	}

	settlement := "final-triggered sweep"
	if atBoot {
		settlement = "boot settlement"
		r.board.show(issue.Key, issue.DispatchStatus)
		r.o.holdOutbox = func(row record.OutboxRow) bool {
			return row.Issue == issue.Key && row.Kind == record.OutboxKindStepRecord
		}
		r.boot()
		if r.supervisor() == oldSupervisor {
			t.Fatal("the boot reused the supervisor that held the discovery callback")
		}
	} else {
		s.countLateFinal(key)
	}

	writes := readWrites()
	if inexact {
		if len(writes) != 2 || writes[1].Answers != nil {
			t.Fatalf("%s used an inexact final and left %d step writes, want start and end with unknown answers", settlement, len(writes))
		}
		return
	}
	want := []record.ModelCalls{{Model: model, Calls: 2}}
	if len(writes) != 3 {
		t.Fatalf("%s for run %s, launch 2: got %d step writes, want start, end and one amendment", settlement, run.Kept.ID, len(writes))
	}
	amendment := writes[2]
	if amendment.Answers == nil || !slices.Equal(*amendment.Answers, want) ||
		amendment.Agent != string(key.Claim) || amendment.Generation != issue.Generation {
		t.Fatalf("%s for run %s, launch 2: amendment by %s for issue generation %d has answers %s, want %v",
			settlement, run.Kept.ID, amendment.Agent, amendment.Generation, showBoundaryAnswers(amendment.Answers), want)
	}
	if n := r.count(`select count(*) from step_late_counts where id = $1`, run.Kept.ID); n != 0 {
		t.Fatalf("%s left %d pending counts for the amended run %s", settlement, n, run.Kept.ID)
	}
}
