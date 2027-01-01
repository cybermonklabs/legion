package daemon

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stream"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testport"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

type restartLiveReadConn struct {
	*stream.Conn
	replies chan<- eventProgressResponse
}

func (c restartLiveReadConn) ModelTotals(ctx context.Context) (runtime.LaunchTotals, error) {
	totals, err := c.Conn.ModelTotals(ctx)
	c.replies <- eventProgressResponse{totals: totals, err: err}
	return totals, err
}

type restartStartRead int

const (
	startCallbackRuns restartStartRead = iota
	startCallbackLostBeforeEnd
	startCallbackLostAfterEnd
)

func TestAnEndedStepRecoversACoveringLiveReadAtBoot(t *testing.T) {
	t.Parallel()
	t.Run("third_call_before_end", func(t *testing.T) {
		checkLiveReadRestart(t, true, startCallbackRuns)
	})
	t.Run("third_call_after_end", func(t *testing.T) {
		checkLiveReadRestart(t, false, startCallbackRuns)
	})
}

func TestAnEndedStepRecoversACoveringStartWhenItsCallbackIsInterrupted(t *testing.T) {
	t.Parallel()
	t.Run("start_read_commits_before_the_end_fact", func(t *testing.T) {
		checkLiveReadRestart(t, true, startCallbackLostBeforeEnd)
	})
	t.Run("end_fact_commits_before_the_start_read", func(t *testing.T) {
		checkLiveReadRestart(t, true, startCallbackLostAfterEnd)
	})
}

func checkLiveReadRestart(t *testing.T, coversEnd bool, startMode restartStartRead) {
	t.Helper()
	interruptStart := startMode != startCallbackRuns
	ctx := t.Context()
	r := newPauseDaemonRig(t, nil)
	pool, records := r.st.Pool(), r.records
	pool.UseProject(r.cfg.Project)

	issue := r.root(r.issue(1), phase.Planning)
	issue.HandedOver, issue.LastDispatchSeq = false, 1
	planner := r.running(issue.Key, claim.RolePlanner, supervise.StateWorking)
	planner.Generation = 2
	planner.Locator.Sandbox.Generation = 2
	planner.Locator.Incarnation = runtime.SandboxIncarnation(planner.Locator.Sandbox.PodUID, 2)
	key := record.LaunchKey{Claim: planner.Token, Generation: 2}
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

	oldCtx, stopOld := context.WithCancel(ctx)
	defer stopOld()
	log, clock := quietLogger(), &heldClock{}
	oldSupervisor := newSupervisor(oldCtx, r.st, r.project, r.cfg.Project, r.cfg.StateDir, log)
	rt := fake.NewRuntime()
	machine, err := supervise.NewMachine(oldCtx, supervise.Deps{Clock: clock, Runtime: rt, Log: log,
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: planner.PluginContract, RefreshGate: supervise.NewRefreshGate(0)}, planner)
	if err != nil {
		t.Fatalf("load the planner's generation-2 machine: %v", err)
	}
	oldSupervisor.members.Store(key.Claim, &member{token: key.Claim, machine: machine})
	oldSupervisor.deps.Runtime = rt
	close(oldSupervisor.restored)
	listener, err := stream.Listen(oldCtx, "tcp://"+testport.LoopbackIP().String()+":0",
		oldSupervisor.helloResolver(api.NewBootTokens(r.st), 15*time.Second),
		stream.Options{RPCTimeout: 15 * time.Second, Log: log, NegotiateModelTotalsOnConnect: true})
	if err != nil {
		t.Fatalf("listen for the original worker stream: %v", err)
	}
	defer func() {
		stopOld()
		testwait.Returns(t, "the old worker stream to stop", func() {
			for range listener.Events() {
			}
		})
	}()
	peer := dialCountingShim(t, listener.Addr(), pauseRigBootToken(key.Claim))
	if got := testwait.Receive(t, "the authenticated generation-2 worker", listener.Events()); got != (stream.Hello{Claim: key.Claim, Generation: key.Generation}) {
		t.Fatalf("worker registration = %#v, want %v", got, key)
	}
	conn, connected := listener.Conn(key.Claim)
	if !connected || conn.(*stream.Conn).Generation() != key.Generation {
		t.Fatalf("there is no authenticated connection for %v", key)
	}
	negotiation, ok := peer.next().(shimwire.NegotiateProtocol)
	if !ok || negotiation.ID == "" {
		t.Fatal("the original worker did not receive a protocol negotiation")
	}
	peer.send(shimwire.Response{ID: negotiation.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
	if err := conn.(*stream.Conn).Negotiate(ctx); err != nil {
		t.Fatalf("negotiate the original worker stream: %v", err)
	}

	replies := make(chan eventProgressResponse, 2)
	oldSupervisor.deps.Conns = totalsConnLookup(func(token claim.Token) (runtime.Conn, bool) {
		c, ok := listener.Conn(token)
		if !ok {
			return nil, false
		}
		return restartLiveReadConn{Conn: c.(*stream.Conn), replies: replies}, true
	})
	collected := make(chan workflow.FactReads, 2)
	oldRuntime := &workflowRuntime{log: log, pool: pool, records: records, totalsClock: clock,
		totalsRead: func(_ []claim.Token, reads workflow.FactReads) { collected <- reads }}
	oldRuntime.outboxWake.Store(&outbox{supervisor: oldSupervisor})
	var startSample, endSample workflow.FactTotals
	var ending bool
	registered := make(chan record.LaunchKey, 1)
	engine := workflow.New(records, workflow.Config{
		Project: r.cfg.Project, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		FinalWriteCovers: oldRuntime.finalWriteCovers,
		ReadTotals: func(issue string, find workflow.FactAgents) *workflow.FactTotals {
			sample := oldRuntime.collectFactTotals(issue, find)
			if ending {
				endSample = *sample
			} else {
				startSample = *sample
			}
			if ending || interruptStart {
				sample.AfterRead = func(launch record.LaunchKey, _ func(context.Context, *record.LaunchRead)) {
					registered <- launch
				}
			}
			return sample
		},
	}, log, workflowtest.Core)

	const model = "fixture/planner"
	startTotals := shimwire.Totals{Read: 1, SetModel: model, Counts: []shimwire.ModelCount{{Model: model, Calls: 1}}}
	endTotals := shimwire.Totals{Read: 3, SetModel: model, Counts: []shimwire.ModelCount{{Model: model, Calls: 3}}}
	answer := func() {
		t.Helper()
		peer.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"assistant","provider":"fixture","model":"planner","stopReason":"stop"}}`)})
		got := testwait.Receive(t, "the authenticated planner's model call", listener.Events())
		done, ok := got.(stream.Answered)
		if !ok || done.Claim != key.Claim || done.Generation != key.Generation || done.Provider != "fixture" || done.Model != "planner" {
			t.Fatalf("model call = %#v, want %s on %v", got, model, key)
		}
	}
	requestTotals := func() shimwire.ModelTotals {
		t.Helper()
		request, ok := peer.next().(shimwire.ModelTotals)
		if !ok || request.ID == "" {
			t.Fatal("the worker did not receive a model totals request")
		}
		return request
	}
	respond := func(request shimwire.ModelTotals, value shimwire.Totals) runtime.LaunchTotals {
		t.Helper()
		peer.send(shimwire.ModelTotalsResult{ID: request.ID, OK: true, Totals: &value})
		reply := testwait.Receive(t, "the worker stream to authenticate the live totals", replies)
		if reply.err != nil || reply.totals.Generation != key.Generation || !reflect.DeepEqual(reply.totals.Totals, value) {
			t.Fatalf("authenticated reply = %+v, error %v, want totals %+v for %v", reply.totals, reply.err, value, key)
		}
		reads := testwait.Receive(t, "the collector to finish storing the live totals", collected)
		if len(reads) != 1 || !reflect.DeepEqual(reads[key].Totals, value) {
			t.Fatalf("the collector returned %+v, want just %v with totals %+v", reads, key, value)
		}
		return reply.totals
	}
	readRun := func() record.Run {
		t.Helper()
		run, err := store.ReadOnly(ctx, pool, "read the planner's retained run", func(ctx context.Context, tx pgx.Tx) (record.Run, error) {
			run, found, err := records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, key.Claim)
			if err == nil && !found {
				err = pgx.ErrNoRows
			}
			return run, err
		})
		if err != nil {
			t.Fatalf("read the planner's retained run: %v", err)
		}
		return run
	}

	answer()
	result, err := intake.ApplyFact(ctx, pool, "test", "start-live-read-restart", intake.ClaimReady{
		Issue: issue.Key, Role: claim.RolePlanner, Launch: key.Generation,
	}, startRetainedModelStep{Engine: engine, issue: issue})
	if err != nil || result.Refusal != nil || result.Unspent || result.Duplicate {
		t.Fatalf("start the planner's run: result %+v, error %v", result, err)
	}
	if interruptStart {
		if got := testwait.Receive(t, "the open run to subscribe for its start read", registered); got != key {
			t.Fatalf("the open run subscribed to %+v, want %+v", got, key)
		}
		open := readRun()
		if !open.AwaitStartRead || open.StartTotals == nil || open.StartTotals.Read != nil {
			t.Fatalf("the unobserved start sample already attached to run %+v", open)
		}
	}
	startRequest := requestTotals()
	respondStart := func() {
		t.Helper()
		startReply := respond(startRequest, startTotals)
		if !startReply.Covers(startSample.Boundary) {
			t.Fatalf("the authenticated start reply did not cover %s: %+v", startSample.Boundary, startReply)
		}
		if interruptStart {
			var newest record.LaunchRead
			if err := pool.QueryRow(ctx, `select newest from claim_launches where claim = $1 and generation = $2`,
				string(key.Claim), int64(key.Generation)).Scan(&newest); err != nil || !reflect.DeepEqual(newest.Totals, startTotals) {
				t.Fatalf("the authenticated start did not commit to the original launch: newest %+v, error %v", newest, err)
			}
		}
	}
	if startMode != startCallbackLostAfterEnd {
		respondStart()
	}
	run := readRun()
	if run.Kept.ID == "" || run.Mark != record.RunOpen || run.Claim != key.Claim ||
		run.StartTotals == nil || !run.StartTotals.Live || run.StartTotals.Generation != key.Generation {
		t.Fatalf("the original run = %+v, want an open generation-2 run", run)
	}
	if !interruptStart && (run.AwaitStartRead || run.StartTotals.Read == nil || !reflect.DeepEqual(run.StartTotals.Read.Totals, startTotals)) {
		t.Fatalf("the original run = %+v, want an open run with its one-call start", run)
	}

	if startMode == startCallbackLostAfterEnd {
		endTotals = startTotals
		endTotals.Read = 2
	} else {
		answer()
		if coversEnd {
			answer()
		}
	}
	ending = true
	result, err = complete(t, ctx, pool, "end-live-read-restart", intake.HandoffComplete{
		Issue: issue.Key, Generation: issue.Generation, Role: claim.RolePlanner, Claim: key.Claim, Entry: run.Entry.Entry,
		Summary: "Planned.", HandoffRecord: "planner-report", HandoffVersion: 1, Session: planner.Session,
	}, engine)
	if err != nil || result.Refusal != nil || result.Unspent || result.Duplicate {
		t.Fatalf("commit the planner's end before replying: result %+v, error %v", result, err)
	}
	if got := testwait.Receive(t, "the ended run to subscribe for a read that the interruption will discard", registered); got != key {
		t.Fatalf("the ended run subscribed to %+v, want %+v", got, key)
	}
	if ended := readRun(); ended.Kept.ID != run.Kept.ID || ended.Mark != record.RunEnded {
		t.Fatalf("the stored run = %+v, want the committed end of %s", ended, run.Kept.ID)
	}
	var pending record.LateCount
	var awaits []int64
	if err := pool.QueryRow(ctx, `select count, awaits from step_late_counts where project = $1 and issue = $2 and id = $3 and agent = $4`,
		r.cfg.Project, issue.Key, run.Kept.ID, string(key.Claim)).Scan(&pending, &awaits); err != nil {
		t.Fatalf("read the pending end of run %s: %v", run.Kept.ID, err)
	}
	var wantStartGeneration uint64
	var wantStart *shimwire.Totals
	var wantStartAt time.Time
	if run.StartTotals.Read == nil {
		wantStartGeneration = key.Generation
	} else {
		wantStart, wantStartAt = &startTotals, run.StartTotals.Read.At
	}
	if pending.Record.Generation != issue.Generation || pending.Starts != run.Ref.Starts() || pending.StartGeneration != wantStartGeneration ||
		pending.AwaitRead == nil || pending.AwaitRead.Span != 0 || pending.AwaitRead.Generation != key.Generation ||
		len(pending.Awaits) != 0 || len(awaits) != 0 || len(pending.Spans) != 1 || pending.Spans[0].End != nil ||
		!reflect.DeepEqual(pending.Spans[0].Start, wantStart) || !pending.StartReadAt.Equal(wantStartAt) ||
		pending.EndBoundary.IsZero() || !pending.EndBoundary.Equal(endSample.Boundary) {
		t.Fatalf("pending count of %s = %+v, indexed final awaits %v, want start wait on generation %d and AwaitRead for launch 2 at %s",
			run.Kept.ID, pending, awaits, wantStartGeneration, endSample.Boundary)
	}
	if startMode == startCallbackLostAfterEnd {
		respondStart()
	}
	if !coversEnd {
		answer()
	}
	observed := respond(requestTotals(), endTotals)
	if !observed.ObservedAt.After(pending.EndBoundary) || observed.StableSince.IsZero() ||
		observed.StableSince.After(pending.EndBoundary) == coversEnd || observed.Covers(pending.EndBoundary) != coversEnd {
		t.Fatalf("live read is stable from %s through %s, want coverage %t of committed end %s",
			observed.StableSince, observed.ObservedAt, coversEnd, pending.EndBoundary)
	}
	reads, finals := endSample.Snapshot()
	read, sampled := reads[key]
	if sampled != coversEnd || len(finals) != 0 || (sampled && (!reflect.DeepEqual(read.Totals, endTotals) || !read.StableSince.Equal(observed.StableSince))) {
		t.Fatalf("end collector snapshot = %+v, pending finals = %v, want only a live read when coverage is %t", reads, finals, coversEnd)
	}

	readLaunch := func(want shimwire.Totals) record.LaunchRead {
		t.Helper()
		var newest record.LaunchRead
		var noFinal bool
		if err := pool.QueryRow(ctx, `select newest, final is null from claim_launches where claim = $1 and generation = $2`,
			string(key.Claim), int64(key.Generation)).Scan(&newest, &noFinal); err != nil {
			t.Fatalf("read the durable launch %v: %v", key, err)
		}
		if !noFinal || !reflect.DeepEqual(newest.Totals, want) || newest.At.Before(observed.ObservedAt) {
			t.Fatalf("launch %v has newest %+v, final absent %t, want totals %+v and no final", key, newest, noFinal, want)
		}
		return newest
	}
	writes := func() []record.StepRecord {
		t.Helper()
		rows, err := pool.Query(ctx, `select payload from outbox where issue = $1 and kind = 'step_record' and payload->>'id' = $2 order by id`,
			issue.Key, run.Kept.ID)
		if err != nil {
			t.Fatalf("read outbox writes for run %s: %v", run.Kept.ID, err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[record.StepRecord])
		if err != nil {
			t.Fatalf("decode outbox writes for run %s: %v", run.Kept.ID, err)
		}
		return got
	}
	stopOld()
	if got := testwait.Receive(t, "the interrupted runtime's worker stream to close", listener.Events()); got != (stream.Closed{Claim: key.Claim}) {
		t.Fatalf("the interrupted stream emitted %#v, want only the planner's close", got)
	}
	newest := readLaunch(endTotals)
	if coversEnd {
		later := shimwire.Totals{Read: 4, SetModel: model, Counts: []shimwire.ModelCount{{Model: model, Calls: 4}}}
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return record.KeepLaunchRead(ctx, tx, key, record.LaunchRead{At: time.Now(), Totals: later}, "")
		}); err != nil {
			t.Fatalf("keep a later read of launch %v: %v", key, err)
		}
		newest = readLaunch(later)
	}
	before := writes()
	if len(before) != 2 || before[0].StartedAt == nil || before[1].EndedAt == nil || before[1].Answers != nil ||
		before[1].Agent != string(key.Claim) || before[1].Generation != issue.Generation {
		t.Fatalf("pre-boot writes for %s = %+v, want the original start and committed end with unknown calls", run.Kept.ID, before)
	}

	r.board.show(issue.Key, issue.DispatchStatus)
	r.o.holdOutbox = func(row record.OutboxRow) bool {
		return row.Issue == issue.Key && row.Kind == record.OutboxKindStepRecord
	}
	r.boot()
	if r.supervisor() == oldSupervisor {
		t.Fatal("the new daemon reused the interrupted runtime's supervisor")
	}
	if after := readLaunch(newest.Totals); !reflect.DeepEqual(after, newest) {
		t.Fatalf("boot changed the original generation's durable newest from %+v to %+v", newest, after)
	}
	after := writes()
	if !coversEnd {
		if !reflect.DeepEqual(after, before) {
			t.Fatalf("boot changed run %s with a noncovering live read: writes = %+v, want the original unknown end", run.Kept.ID, after)
		}
		return
	}
	if len(after) != 3 || !reflect.DeepEqual(after[:2], before) {
		t.Fatalf("boot recovery for %s, launch 2: got %d step writes, want the original start and end and one live-read amendment", run.Kept.ID, len(after))
	}
	amendment := after[2]
	want := []record.ModelCalls{{Model: model, Calls: 2}}
	if startMode == startCallbackLostAfterEnd {
		want = []record.ModelCalls{}
	}
	if amendment.StartedAt != nil || amendment.EndedAt != nil || amendment.Agent != string(key.Claim) ||
		amendment.Generation != issue.Generation || amendment.Answers == nil || !slices.Equal(*amendment.Answers, want) {
		t.Fatalf("boot amendment for %s from launch 2 = %+v, answers %s, want only an amendment with %v",
			run.Kept.ID, amendment, showBoundaryAnswers(amendment.Answers), want)
	}
	if n := r.count(`select count(*) from step_late_counts where id = $1`, run.Kept.ID); n != 0 {
		t.Fatalf("boot left %d deferred counts for amended run %s, want none", n, run.Kept.ID)
	}
	if err := store.TransactScoped(ctx, pool, "repeat the boot count sweep", treelock.Exclusive(), engine.CountStoredFinals); err != nil {
		t.Fatalf("repeat the boot count sweep: %v", err)
	}
	if repeated := writes(); !reflect.DeepEqual(repeated, after) {
		t.Fatalf("the repeated sweep changed the retained step writes: %+v", repeated)
	}
}
