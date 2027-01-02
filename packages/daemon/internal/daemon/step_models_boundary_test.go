package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type stepModelBoundaryCase struct {
	name, finalRoute                string
	lateAnswer, legacy, withholdEnd bool
}

func TestAnAgentEndedStepPublishesItsDeferredModelCounts(t *testing.T) {
	t.Parallel()
	checkAgentEndedStepModelCounts(t, true, stepModelBoundaryCase{})
}

func TestAnEndedStepCountsTheFinalAfterAnExitedRefusal(t *testing.T) {
	t.Parallel()
	checkAgentEndedStepModelCounts(t, true, stepModelBoundaryCase{finalRoute: "exited"})
}

func TestAnEndedStepOnlyCountsAFinalThatCoversItsBoundary(t *testing.T) {
	t.Parallel()
	for _, tc := range []stepModelBoundaryCase{
		{name: "final_write_under_way", finalRoute: "under way", lateAnswer: true},
		{name: "disconnected_final_already_kept", finalRoute: "kept", lateAnswer: true},
		{name: "control_final_after_end_without_later_answer", finalRoute: "kept"},
		{name: "legacy_count_with_final_write_under_way", finalRoute: "under way", lateAnswer: true, legacy: true},
		{name: "legacy_count_with_disconnected_final", finalRoute: "kept", lateAnswer: true, legacy: true},
		{name: "legacy_count_with_a_retained_boundary", finalRoute: "kept", legacy: true},
		{name: "legacy_count_without_a_boundary_to_verify", finalRoute: "kept", legacy: true, withholdEnd: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkAgentEndedStepModelCounts(t, true, tc)
		})
	}
}

func TestAnEndedStepWithANonCountingWorkerDoesNotWarnAboutMissingFinalTotals(t *testing.T) {
	t.Parallel()
	checkAgentEndedStepModelCounts(t, false, stepModelBoundaryCase{})
}

func checkAgentEndedStepModelCounts(t *testing.T, modelTotals bool, tc stepModelBoundaryCase) {
	t.Helper()
	finalRoute, lateAnswer, legacy := tc.finalRoute, tc.lateAnswer, tc.legacy
	ctx := t.Context()
	board := newHistoricalStepReader(t)
	issue := record.Issue{Key: board.key, Tree: board.key, Project: board.cfg.Project, Title: board.title,
		Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1,
		Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo}
	base := newOwnerBase(t)
	pool, records := base.pool, base.records
	pool.UseProject(board.cfg.Project)
	planner, err := claim.NewToken(board.project, issue.Key, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
			return err
		}
		steps := slices.Clone(record.TodaysSteps)
		for i := range steps {
			steps[i].Issue, steps[i].Generation = issue.Key, issue.Generation
		}
		plan := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Source: record.PlanSourceDefault, GivenAt: time.Now()}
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
		t.Fatal(err)
	}
	st := outboxTreeStore(t, pool, issue.Key)
	if _, err := st.PutClaim(ctx, supervise.Claim{Token: planner, Project: board.project, Issue: issue.Key, Tree: issue.Key,
		Role: claim.RolePlanner, State: supervise.StateWorking, Generation: 2, ServingGeneration: 1,
		Session: "ses-model-counts", SessionFile: "/tmp/ses-model-counts.jsonl", Locator: &runtime.Locator{
			Runtime: runtime.RuntimeTmux, Claim: planner, Incarnation: "4242:2", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"},
		}}); err != nil {
		t.Fatal(err)
	}
	listener, err := stream.Listen(ctx, "tcp://127.0.0.1:0", func(token string) (claim.Token, uint64, bool, bool, error) {
		return planner, 2, false, token == "model-count-fixture", nil
	}, stream.Options{RPCTimeout: 15 * time.Second, Log: quietLogger(), NegotiateModelTotalsOnConnect: true})
	if err != nil {
		t.Fatal(err)
	}
	peer := dialHelloUntilAcked(t, listener.Addr(), shimwire.Hello2{BootToken: "model-count-fixture", ModelTotals: modelTotals})
	if got := testwait.Receive(t, "the planner's authenticated stream", listener.Events()); got != (stream.Hello{Claim: planner, Generation: 2}) {
		t.Fatalf("worker registration = %#v", got)
	}
	conn, connected := listener.Conn(planner)
	if !connected {
		t.Fatal("the authenticated planner is not connected")
	}
	if modelTotals {
		negotiation := peer.next().(shimwire.NegotiateProtocol)
		peer.send(shimwire.Response{ID: negotiation.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		if err := conn.(*stream.Conn).Negotiate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	walk := newTotalsWalk(t, nil)
	walk.sup.ctx = ctx
	plannerMember, _ := walk.sup.members.Load(totalsPlanner)
	walk.sup.members.Store(planner, plannerMember)
	walk.sup.deps.Conns = listener
	walk.w.pool, walk.w.records, walk.w.totalsClock = pool, records, supervise.RealClock{}
	sampled := make(chan struct{}, 2)
	walk.w.totalsRead = func([]claim.Token, workflow.FactReads) { sampled <- struct{}{} }
	observeUnavailable := func(side string, wantAttempts int) {
		t.Helper()
		testwait.ReceiveWithin(t, 5*time.Second, "the "+side+" totals read", "the authenticated worker did not offer model totals", sampled)
		attempts := linesOf(t, walk.logs, noTotalsLine)
		if len(attempts) != wantAttempts {
			t.Fatalf("the %s sampler logged %v, want %d unavailable totals reads", side, attempts, wantAttempts)
		}
		attempt := attempts[wantAttempts-1]
		if attempt["claim"] != string(planner) || attempt["generation"] != float64(2) || attempt["reason"] != "the shim does not count" {
			t.Fatalf("the %s sampler logged %v, want the non-counting claim %s on launch 2", side, attempt, planner)
		}
		t.Logf("The %s sampler logged %v for issue %s.", side, attempt, issue.Key)
	}
	discovering, discover := make(chan struct{}), make(chan struct{})
	releaseDiscovery := sync.OnceFunc(func() { close(discover) })
	defer releaseDiscovery()
	holdDiscovery := false
	engine := workflow.New(records, workflow.Config{Project: board.cfg.Project, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), FinalWriteCovers: walk.w.finalWriteCovers,
		ReadTotals: func(issue string, find workflow.FactAgents) *workflow.FactTotals {
			if !holdDiscovery {
				return walk.w.collectFactTotals(issue, find)
			}
			return walk.w.collectFactTotals(issue, func(ctx context.Context) ([]claim.Token, error) {
				close(discovering)
				select {
				case <-discover:
					return find(ctx)
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			})
		}}, jsonLogger(walk.logs), workflowtest.Core)

	const model = "fixture/planner"
	const message = `{"type":"message_end","message":{"role":"assistant","provider":"fixture","model":"planner","stopReason":"stop"}}`
	answer := func() {
		peer.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(message)})
		event := testwait.Receive(t, "the planner's model response on the authenticated stream", listener.Events())
		answered, ok := event.(stream.Answered)
		if !ok || answered.Claim != planner || answered.Generation != 2 || model != shimwire.ModelName(answered.Provider, answered.Model) {
			t.Fatalf("expected an assistant response for %s from %s launch 2, got %#v", model, planner, event)
		}
	}
	if modelTotals {
		answer()
	}
	started := make(chan error, 1)
	go func() {
		result, err := intake.ApplyFact(ctx, pool, "test", "open-retained-plan", intake.ClaimReady{Issue: issue.Key, Role: claim.RolePlanner, Launch: 2},
			startRetainedModelStep{Engine: engine, issue: issue})
		if err == nil && (result.Refusal != nil || result.Unspent || result.Duplicate) {
			err = fmt.Errorf("start retained plan: %+v", result)
		}
		started <- err
	}()
	var baseline shimwire.ModelTotals
	if modelTotals {
		var ok bool
		baseline, ok = peer.next().(shimwire.ModelTotals)
		if !ok {
			t.Fatal("the authenticated worker did not get a start totals request")
		}
	} else {
		observeUnavailable("start", 1)
	}
	if err := testwait.Receive(t, "the step start to commit without the start sample", started); err != nil {
		t.Fatal(err)
	}
	readRun := func() record.Run {
		run, err := store.ReadOnly(ctx, pool, "read the planner's authentic start", func(ctx context.Context, tx pgx.Tx) (record.Run, error) {
			run, found, err := records.RunOfClaim(ctx, tx, issue.Key, 1, planner)
			if !found && err == nil {
				return run, fmt.Errorf("no retained run for %s on %s", planner, issue.Key)
			}
			return run, err
		})
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	run := readRun()
	if modelTotals {
		if run.Mark != record.RunOpen || run.StartTotals == nil || run.StartTotals.Generation != 2 || run.StartTotals.Read != nil {
			t.Fatalf("run before its start sample returned = %+v, want the open original run with unknown start totals on launch 2", run)
		}
		peer.send(shimwire.ModelTotalsResult{ID: baseline.ID, OK: true, Totals: &shimwire.Totals{Read: 2, SetModel: model,
			Counts: []shimwire.ModelCount{{Model: model, Calls: 1}}}})
		testwait.Receive(t, "the sampler to finish keeping the start observation", sampled)
		run = readRun()
		if run.StartTotals == nil || run.StartTotals.Generation != 2 || run.StartTotals.Read == nil || run.StartTotals.Read.Totals.Read != 2 {
			t.Fatalf("run after its start sample = %+v, want exact start read 2 of launch 2; sampler log:\n%s", run.StartTotals, walk.logs.String())
		}
		answer()
		answer()
	} else if run.Mark != record.RunOpen || run.Kept.ID == "" || run.Claim != planner {
		t.Fatalf("stored start = %+v, want the open step for %s on %s", run, planner, issue.Key)
	}

	client := typedPlanDispatchClient(t, board.cfg)
	runner := &outbox{dispatch: client}
	publish := func(row record.StepRecord) {
		t.Helper()
		if err := runner.publishStepRecord(ctx, record.OutboxRow{Issue: issue.Key, Kind: record.OutboxKindStepRecord}, row); err != nil {
			t.Fatal(err)
		}
	}
	writes := func() []record.StepRecord {
		t.Helper()
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		rows, err := pool.Query(ctx, `select payload from outbox where issue = $1 and kind = 'step_record' and payload->>'id' = $2 order by id`, issue.Key, run.Kept.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var writes []record.StepRecord
		for rows.Next() {
			var write record.StepRecord
			if err := rows.Scan(&write); err != nil {
				t.Fatal(err)
			}
			writes = append(writes, write)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return writes
	}
	receipt := writeModelCountPlan(t, client, issue.Key, "ses-model-counts", run, 2, writes())
	holdDiscovery = !modelTotals || finalRoute != "" && finalRoute != "exited"
	ended := make(chan error, 1)
	go func() {
		result, err := complete(t, ctx, pool, "complete-retained-planning", intake.HandoffComplete{Issue: issue.Key, Generation: 1,
			Role: claim.RolePlanner, Claim: planner, Entry: run.Entry.Entry, Summary: receipt.Summary,
			HandoffRecord: receipt.HandoffID, HandoffVersion: receipt.HandoffVersion, Report: receipt.Body}, engine)
		if err == nil && (result.Refusal != nil || result.Unspent || result.Duplicate) {
			err = fmt.Errorf("complete retained planning: %+v", result)
		}
		ended <- err
	}()
	var ending shimwire.ModelTotals
	if !holdDiscovery {
		var ok bool
		ending, ok = peer.next().(shimwire.ModelTotals)
		if !ok {
			t.Fatal("the authenticated worker did not get an end totals request")
		}
	} else {
		testwait.ReceiveWithin(t, 5*time.Second, "the handoff sampler's discovery", "the fixture has not released discovery yet", discovering)
	}
	if err := testwait.ReceiveWithin(t, 2*time.Second, "the planner's committed handoff", "the model sampler must be off the fact's critical path", ended); err != nil {
		t.Fatal(err)
	}
	if !modelTotals {
		releaseDiscovery()
		observeUnavailable("end", 2)
		if current, ok := listener.Conn(planner); !ok || current != conn {
			t.Fatal("the planner's authenticated stream did not stay connected through the end read")
		}
		if completed := readRun(); completed.Ref != run.Ref || completed.Kept.ID != run.Kept.ID || completed.Mark != record.RunEnded {
			t.Fatalf("stored completion = %+v, want the committed end of %s", completed, run.Kept.ID)
		}
	}
	before := writes()
	if len(before) != 2 || before[0].StartedAt == nil || before[1].EndedAt == nil || before[1].Answers != nil {
		t.Fatalf("the planner's writes before its deferred end sample = %+v, want start and end with unknown answers", before)
	}
	originalRows := len(before)
	if finalRoute != "" {
		key := record.LaunchKey{Claim: planner, Generation: 2}
		readLate := func() record.LateCount {
			t.Helper()
			var late record.LateCount
			if err := pool.QueryRow(ctx, `select count from step_late_counts where issue = $1 and id = $2 and agent = $3`,
				issue.Key, run.Kept.ID, string(planner)).Scan(&late); err != nil {
				t.Fatalf("read exact ended step's deferred sample: %v", err)
			}
			return late
		}
		late := readLate()
		awaited := record.AwaitedEnd{Span: 0, Generation: 2}
		if late.Record.Generation != 1 || late.Starts != run.Ref.Starts() || late.AwaitRead == nil ||
			*late.AwaitRead != awaited || len(late.Spans) != 1 ||
			late.Spans[0].Start == nil || !slices.Equal(late.Spans[0].Start.Counts, []shimwire.ModelCount{{Model: model, Calls: 1}}) {
			t.Fatalf("deferred end of %s has the wrong run or start baseline: %+v", run.Kept.ID, late)
		}
		if finalRoute == "exited" {
			peer.send(shimwire.ModelTotalsResult{ID: ending.ID, Error: shimwire.ModelTotalsExited})
			testwait.ReceiveWithin(t, 2*time.Second, "the sampler to await the exiting launch's final", "the final has not been sent", walk.waits())
			pending := readLate()
			if pending.AwaitRead != nil || !slices.Equal(pending.Awaits, []record.AwaitedEnd{awaited}) {
				t.Fatalf("the exited refusal left %+v, want only an awaited final from launch 2", pending)
			}
		}
		if legacy {
			late.Awaits = []record.AwaitedEnd{*late.AwaitRead}
			late.AwaitRead = nil
			late.StartReadAt, late.EndBoundary = time.Time{}, time.Time{}
			late.Starts = 0
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.KeepLateCount(ctx, tx, late)
			}); err != nil {
				t.Fatalf("keep a legacy pending count for the same ended step: %v", err)
			}
			var oldShape bool
			if err := pool.QueryRow(ctx, `select awaits = array[2]::bigint[] and count ? 'awaits'
				and not (count ?| array['starts', 'awaitRead', 'boundaryAwaits', 'endBoundary', 'startReadAt'])
				from step_late_counts where id = $1 and agent = $2`, run.Kept.ID, string(planner)).Scan(&oldShape); err != nil || !oldShape {
				t.Fatalf("legacy pending count for %s has old shape = %t, error %v", run.Kept.ID, oldShape, err)
			}
		}
		if tc.withholdEnd {
			tag, err := pool.Exec(ctx, `delete from outbox where issue = $1 and kind = 'step_record'
				and payload->>'id' = $2 and payload->>'ended_at' is not null`, issue.Key, run.Kept.ID)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("withhold the original step end before its final: deleted %d rows, error %v", tag.RowsAffected(), err)
			}
			originalRows--
			read, err := board.readSteps()
			if err != nil || slices.ContainsFunc(read.records(), func(step stepRecordRead) bool {
				return step.ID == run.Kept.ID && step.EndedAt != nil
			}) {
				t.Fatalf("the withheld end of %s was already in Dispatch: %+v, error %v", run.Kept.ID, read, err)
			}
		}
		if connected, ok := listener.Conn(planner); !ok || connected != conn {
			t.Fatal("the authenticated planner stream was replaced before the final")
		}
		commitObserved := time.Now()
		finalCounts := []shimwire.ModelCount{{Model: model, Calls: 3}}
		if lateAnswer {
			answer()
			finalCounts = []shimwire.ModelCount{{Model: model, Calls: 4}}
		}
		finalTotals := shimwire.Totals{Read: 3, SetModel: model, Counts: finalCounts}
		arrived, keep := make(chan stream.FinalTotals, 1), make(chan struct{})
		releaseFinal := sync.OnceFunc(func() { close(keep) })
		defer releaseFinal()
		counted := make(chan struct{}, 1)
		walk.sup.store, walk.sup.log = st, jsonLogger(walk.logs)
		plannerMember.(*member).inbox = newInbox()
		passed := make(chan struct{}, 1)
		walk.sup.streamPassed = func() <-chan struct{} {
			passed <- struct{}{}
			return listener.Pass()
		}
		supervision := &supervision{supervisor: walk.sup, stream: listener, log: walk.sup.log,
			plan: plan{totalsClock: supervise.RealClock{}, beforeKeepFinal: func(final stream.FinalTotals) {
				arrived <- final
				<-keep
			}},
			finalKept: func(ctx context.Context, tx pgx.Tx) error {
				if err := engine.CountLateFinal(ctx, tx); err != nil {
					return err
				}
				pg.OnCommit(ctx, func() { counted <- struct{}{} })
				return nil
			}}
		go supervision.pump()
		peer.send(shimwire.ModelTotalsFinal{Totals: finalTotals})
		if err := peer.conn.Close(); err != nil {
			t.Fatal(err)
		}
		final := testwait.ReceiveWithin(t, 5*time.Second, "the stream pump's final write", "the worker sent a valid final on its authenticated stream", arrived)
		if final.Claim != key.Claim || final.Generation != key.Generation || final.Totals.Read != 3 ||
			!slices.Equal(final.Totals.Counts, finalCounts) {
			t.Fatalf("the stream pump got final %+v, want %v of %s launch 2", final, finalCounts, planner)
		}
		testwait.WithinPolling(t, 2*time.Second, 10*time.Millisecond, "the authenticated launch to disconnect", func() bool {
			_, live := listener.Conn(planner)
			return !live
		})
		if view := plannerMember.(*member).machine.View(); view.Locator == nil || view.Generation != 2 {
			t.Fatalf("the runtime should still show the disconnected launch: %+v", view)
		}
		write, known := walk.sup.finals.startedWrite(key)
		if !known {
			t.Fatal("the pump never began the authenticated final write")
		}
		if finalRoute == "under way" {
			releaseDiscovery()
			testwait.ReceiveWithin(t, 2*time.Second, "the sampler's wait on the final write under way", "the write is held before PostgreSQL", walk.waits())
			select {
			case <-passed:
				t.Fatal("the sampler reached the gone-launch path before waiting on the write under way")
			default:
			}
		}
		t.Logf("retained step %s is awaiting launch 2 with unknown answers before the authenticated final is kept", run.Kept.ID)
		releaseFinal()
		testwait.ReceiveWithin(t, 5*time.Second, "the authenticated final write", "the fixture released its write gate", write.done)
		testwait.ReceiveWithin(t, 5*time.Second, "the committed late-final sweep", "the supervisor runs the sweep after storing the final", counted)
		if finalRoute == "kept" {
			releaseDiscovery()
			testwait.ReceiveWithin(t, 2*time.Second, "the sampler's pass over the disconnected stream", "discovery resumed after the final was kept", passed)
		}
		testwait.ReceiveWithin(t, 5*time.Second, "the returned sampler", "the final is kept and any deferred callback must have finished", sampled)
		var kept record.LaunchRead
		readback, cancelReadback := context.WithTimeout(ctx, 5*time.Second)
		defer cancelReadback()
		if err := pool.QueryRow(readback, `select final from claim_launches where claim = $1 and generation = 2`,
			string(planner)).Scan(&kept); err != nil {
			t.Fatalf("read the authenticated generation's kept final: %v", err)
		}
		if kept.Totals.Read != 3 || !slices.Equal(kept.Totals.Counts, finalCounts) || !kept.At.After(commitObserved) {
			t.Fatalf("kept final = %+v, want read 3 with %v received after the handoff committed", kept, finalCounts)
		}
		var waiting bool
		if err := pool.QueryRow(readback, `select exists (
			select 1 from step_late_counts where issue = $1 and id = $2 and agent = $3
		)`, issue.Key, run.Kept.ID, string(planner)).Scan(&waiting); err != nil || waiting {
			t.Fatalf("after the final settled, step %s still waiting = %t, error %v", run.Kept.ID, waiting, err)
		}
		t.Logf("issue %s run %s generation 1 claim %s launch 2: start read 2 had 1 call, handoff committed, final read 3 kept %v, late-final sweep committed; route %s",
			issue.Key, run.Kept.ID, planner, finalCounts, finalRoute)
	}
	for _, write := range before[1:] {
		publish(write)
	}
	step := run.Ref.Place()
	read, err := board.readSteps()
	unknown := read.find(step.Kind, step.Place, 1)
	if err != nil || unknown.ID != run.Kept.ID || unknown.EndedAt == nil || unknown.Answers != nil {
		t.Fatalf("published ended step before the sample = %+v, error %v, want %s with unknown answers", unknown, err, run.Kept.ID)
	}
	if !modelTotals {
		readback, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var aged int64
		err := store.TransactScoped(readback, pool, "sweep the planner's expired model count", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `update step_late_counts
				set count = jsonb_set(count, '{keptAt}', to_jsonb(now() - make_interval(secs => $1)))
				where project = $2 and issue = $3 and id = $4 and agent = $5`,
				record.LateCountKept.Seconds()+1, issue.Project, issue.Key, run.Kept.ID, string(planner))
			if err != nil {
				return err
			}
			aged = tag.RowsAffected()
			return engine.CountLateFinal(ctx, tx)
		})
		if err != nil {
			t.Fatalf("age and sweep the late count of %s: %v", run.Kept.ID, err)
		}
		if aged != 1 {
			t.Fatalf("aged %d pending counts of %s, want exactly one row for the expiry check", aged, run.Kept.ID)
		}
		t.Logf("Aged %d pending rows for issue %s, step %s and claim %s and committed the sweep.", aged, issue.Key, run.Kept.ID, planner)
		var waiting bool
		if err := pool.QueryRow(readback, `select exists (
			select 1 from step_late_counts where project = $1 and issue = $2 and id = $3 and agent = $4
		)`, issue.Project, issue.Key, run.Kept.ID, string(planner)).Scan(&waiting); err != nil || waiting {
			t.Fatalf("after the sweep, step %s still waiting = %t, error %v", run.Kept.ID, waiting, err)
		}
		settled := writes()
		if len(settled) != 2 || settled[0].Answers != nil || settled[1].Answers != nil {
			t.Fatalf("durable writes after the sweep = %+v, want only the start and end with unknown answers", settled)
		}
		read, err := board.readSteps()
		got := read.find(step.Kind, step.Place, 1)
		if err != nil || read.Issue != issue.Key || got.ID != run.Kept.ID || got.Agent != string(planner) ||
			got.Generation != issue.Generation || got.StartedAt == nil || got.EndedAt == nil || got.Result != "passed" || got.Answers != nil {
			t.Fatalf("published step after the sweep = %+v on %s, error %v, want the completed step %s on %s with unknown answers",
				got, read.Issue, err, run.Kept.ID, issue.Key)
		}
		expiry := 0
		for line := range strings.SplitSeq(walk.logs.String(), "\n") {
			if line == "" {
				continue
			}
			var entry map[string]any
			if err := json.Unmarshal([]byte(line), &entry); err != nil {
				t.Fatalf("decode the expiry diagnostic: %v", err)
			}
			if entry["issue"] != issue.Key || entry["step"] != got.ID || entry["agent"] != string(planner) || entry["bound"] == nil {
				continue
			}
			awaited, _ := entry["awaited"].([]any)
			bound, _ := entry["bound"].(float64)
			if entry["level"] != "INFO" || bound <= 0 ||
				entry["reason"] != "model totals unavailable" || len(awaited) != 1 || awaited[0] != float64(2) {
				t.Fatalf("the late count expired with %+v, want the unavailable launch 2 and its bound at info level", entry)
			}
			expiry++
		}
		if expiry != 1 {
			t.Fatalf("the expiry of the unavailable launch has %d diagnostics, want one", expiry)
		}
		return
	}
	if finalRoute != "" {
		settled := writes()
		if len(settled) < originalRows {
			t.Fatalf("settled step %s has %d writes, want at least %d original writes", run.Kept.ID, len(settled), originalRows)
		}
		for _, write := range settled[originalRows:] {
			publish(write)
		}
		read, err = board.readSteps()
		got := read.find(step.Kind, step.Place, 1)
		if err != nil || got.ID != run.Kept.ID || got.EndedAt == nil || got.Agent != string(planner) || got.Generation != 1 {
			t.Fatalf("read the exact ended Dispatch step %s: %+v, error %v", run.Kept.ID, got, err)
		}
		if lateAnswer || tc.withholdEnd {
			var durable *[]record.ModelCalls
			if len(settled) > originalRows {
				durable = settled[len(settled)-1].Answers
			}
			if len(settled) != originalRows || got.Answers != nil {
				t.Fatalf("boundary overcount on %s: %d PostgreSQL writes, PostgreSQL answers %s, Dispatch answers %s; want %d original writes and unknown answers",
					got.ID, len(settled), showBoundaryAnswers(durable), showBoundaryAnswers(got.Answers), originalRows)
			}
			t.Logf("settled step %s has unavailable end totals and still shows unknown answers in Dispatch", got.ID)
		} else {
			want := []record.ModelCalls{{Model: model, Calls: 2}}
			if len(settled) != 3 || settled[2].Answers == nil || !slices.Equal(*settled[2].Answers, want) ||
				got.Answers == nil || !slices.Equal(*got.Answers, []stepAnswerRead{{Model: model, Calls: 2}}) {
				t.Fatalf("control %s: durable step writes %d, Dispatch answers %s; want a single amendment with %v",
					got.ID, len(settled), showBoundaryAnswers(got.Answers), want)
			}
			t.Logf("control %s: PostgreSQL and Dispatch retained two in-step calls to %s", got.ID, model)
		}
		return
	}
	peer.send(shimwire.ModelTotalsResult{ID: ending.ID, OK: true, Totals: &shimwire.Totals{Read: 3, SetModel: model,
		Counts: []shimwire.ModelCount{{Model: model, Calls: 3}}}})
	var amended []record.StepRecord
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "the exact late model count amendment", func() bool {
		amended = writes()
		return len(amended) > len(before)
	})
	if len(amended) != 3 {
		t.Fatalf("the planner's durable step has %d writes, want start, end, and one amendment", len(amended))
	}
	publish(amended[2])
	read, err = board.readSteps()
	got := read.find(step.Kind, step.Place, 1)
	if err != nil || got.ID != run.Kept.ID || got.EndedAt == nil || got.SetModel != model || got.Answers == nil || len(*got.Answers) != 1 ||
		(*got.Answers)[0].Model != model || (*got.Answers)[0].Calls != 2 {
		t.Fatalf("published planner step = %+v, error %v, want two calls to %s on ended run %s", got, err, model, run.Kept.ID)
	}
	t.Logf("Dispatch published two calls to %s on %s after nonfinal reads 2 and 3 of generation 2", model, got.ID)
}

func writeModelCountPlan(t *testing.T, client *dispatch.HTTPClient, issue, session string, run record.Run, launch uint64, opened []record.StepRecord) report.Receipt {
	t.Helper()
	ctx := t.Context()
	if len(opened) != 1 || opened[0].StartedAt == nil || opened[0].EndedAt != nil {
		t.Fatalf("the planner's writes before completion = %+v, want the open start", opened)
	}
	runner := &outbox{dispatch: client}
	if err := runner.publishStepRecord(ctx, record.OutboxRow{Issue: issue, Kind: record.OutboxKindStepRecord}, opened[0]); err != nil {
		t.Fatal(err)
	}

	binding := uuid.NewString()
	if err := client.BindReportLaunch(ctx, issue, run.Kept.ID, launch, report.Binding{
		Session: session, Start: run.Ref.Starts(), BindingID: binding,
	}); err != nil {
		t.Fatalf("bind the planner's launch to its retained step %s: %v", run.Kept.ID, err)
	}
	receipt, err := client.SubmitRunReport(ctx, issue, run.Kept.ID, report.Submission{
		Launch: launch, Session: session, BindingID: binding,
		Facts: report.Facts{Summary: "Planned.", Body: handoffReport(issue, session, "plan")},
	})
	if err != nil || !receipt.ForLaunch(issue, run.Kept.ID, launch, session) || receipt.Status != report.Accepted ||
		receipt.HandoffID == "" || receipt.HandoffVersion < 1 {
		t.Fatalf("write the plan of %s for %s: receipt %+v, error %v", issue, session, receipt, err)
	}
	return receipt
}

func showBoundaryAnswers[T any](answers *[]T) string {
	if answers == nil {
		return "unknown"
	}
	return fmt.Sprint(*answers)
}

type startRetainedModelStep struct {
	*workflow.Engine
	issue record.Issue
}

func (s startRetainedModelStep) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	return intake.Result{}, s.StartStepRecord(ctx, tx, s.issue)
}
