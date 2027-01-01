package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sync"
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
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestAnEndedStepRefreshesAnEarlierQueuedModelSnapshot(t *testing.T) {
	t.Parallel()
	t.Run("coverage_proof", func(t *testing.T) { checkSharedStepSnapshot(t, true) })
	t.Run("legacy_reply", func(t *testing.T) { checkSharedStepSnapshot(t, false) })
}

func checkSharedStepSnapshot(t *testing.T, proveCoverage bool) {
	t.Helper()
	ctx := t.Context()
	const generation = 2
	const model = "fixture/planner"
	const session = "ses-shared-snapshot"
	const boot = "shared-snapshot-fixture"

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
	key := record.LaunchKey{Claim: planner, Generation: generation}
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
		Role: claim.RolePlanner, State: supervise.StateWorking, Generation: generation, ServingGeneration: 1,
		Session: session, SessionFile: "/tmp/" + session + ".jsonl", Locator: &runtime.Locator{
			Runtime: runtime.RuntimeTmux, Claim: planner, Incarnation: "4242:2", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"},
		}}); err != nil {
		t.Fatal(err)
	}

	readerHeld, readerRelease := make(chan struct{}), make(chan struct{})
	releaseReader := sync.OnceFunc(func() { close(readerRelease) })
	defer releaseReader()
	log := slog.New(&pausingHandler{Handler: quietLogger().Handler(), msg: "worker-stream: ignoring a line that is not a JSON object",
		reached: readerHeld, release: readerRelease, once: &sync.Once{}})
	listener, err := stream.Listen(ctx, "tcp://127.0.0.1:0", func(token string) (claim.Token, uint64, bool, bool, error) {
		return planner, generation, false, token == boot, nil
	}, stream.Options{RPCTimeout: 15 * time.Second, Log: log, NegotiateModelTotalsOnConnect: true})
	if err != nil {
		t.Fatal(err)
	}
	peer := dialHelloUntilAcked(t, listener.Addr(), shimwire.Hello2{BootToken: boot, ModelTotals: true})
	if got := testwait.Receive(t, "the authenticated generation 2 stream", listener.Events()); got != (stream.Hello{Claim: planner, Generation: generation}) {
		t.Fatalf("worker registration = %#v", got)
	}
	conn, ok := listener.Conn(planner)
	if !ok {
		t.Fatal("the authenticated planner is not connected")
	}
	negotiation := peer.next().(shimwire.NegotiateProtocol)
	peer.send(shimwire.Response{ID: negotiation.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
	if err := conn.(*stream.Conn).Negotiate(ctx); err != nil {
		t.Fatal(err)
	}

	walk := newTotalsWalk(t, nil)
	walk.sup.ctx = ctx
	plannerMember, _ := walk.sup.members.Load(totalsPlanner)
	walk.sup.members.Store(planner, plannerMember)
	observed := make(chan eventProgressResponse, 4)
	walk.sup.deps.Conns = totalsConns{planner: totalsConn{Conn: conn, read: func(ctx context.Context) (runtime.LaunchTotals, error) {
		totals, err := conn.ModelTotals(ctx)
		observed <- eventProgressResponse{totals: totals, err: err}
		return totals, err
	}}}
	walk.w.pool, walk.w.records, walk.w.totalsClock = pool, records, supervise.RealClock{}
	sampled := make(chan struct{}, 3)
	walk.w.totalsRead = func([]claim.Token, workflow.FactReads) { sampled <- struct{}{} }
	joined := make(chan claim.Token, 2)
	walk.w.modelTotalsJoined = func(token claim.Token) { joined <- token }
	samples := make(chan *workflow.FactTotals, 3)
	engine := workflow.New(records, workflow.Config{Project: board.cfg.Project, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), FinalWriteCovers: walk.w.finalWriteCovers,
		ReadTotals: func(issue string, find workflow.FactAgents) *workflow.FactTotals {
			sample := walk.w.collectFactTotals(issue, find)
			samples <- sample
			return sample
		}}, jsonLogger(walk.logs), workflowtest.Core)

	messageEnd := shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"assistant","provider":"fixture","model":"planner","stopReason":"stop"}}`)}
	var calls, reads uint64
	completeCall := func() time.Time {
		calls++
		completedAt := time.Now()
		peer.send(messageEnd)
		return completedAt
	}
	awaitCall := func() time.Time {
		t.Helper()
		wanted := stream.Answered{Claim: planner, Generation: generation, ConnSequence: conn.Sequence(), Provider: "fixture", Model: "planner"}
		if got := testwait.Receive(t, "a model message_end on the authenticated stream", listener.Events()); got != wanted {
			t.Fatalf("model answer = %#v, want %#v", got, wanted)
		}
		return time.Now()
	}
	snapshot := func(request shimwire.ModelTotals) shimwire.ModelTotalsResult {
		reads++
		return shimwire.ModelTotalsResult{ID: request.ID, OK: true, Totals: &shimwire.Totals{
			Read: reads, SetModel: model, Counts: []shimwire.ModelCount{{Model: model, Calls: calls}},
		}}
	}
	awaitSample := func(read, calls uint64) runtime.LaunchTotals {
		t.Helper()
		got := testwait.Receive(t, "an authenticated model totals receipt", observed)
		want := []shimwire.ModelCount{{Model: model, Calls: calls}}
		if got.err != nil || got.totals.Generation != generation || got.totals.Totals.Read != read || !slices.Equal(got.totals.Totals.Counts, want) {
			t.Fatalf("authenticated reply = %+v (%v), want launch 2 read %d with %v", got.totals, got.err, read, want)
		}
		return got.totals
	}
	completeCall()
	awaitCall()
	readRun := func() record.Run {
		t.Helper()
		run, err := store.ReadOnly(ctx, pool, "read the shared snapshot fixture's planning run", func(ctx context.Context, tx pgx.Tx) (record.Run, error) {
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
	ready := intake.ClaimReady{Issue: issue.Key, Role: claim.RolePlanner, Launch: generation}
	applyResult := func(result intake.Result, err error) error {
		if err == nil && (result.Refusal != nil || result.Unspent || result.Duplicate) {
			return fmt.Errorf("apply retained planning fact: %+v", result)
		}
		return err
	}
	started := make(chan error, 1)
	go func() {
		started <- applyResult(intake.ApplyFact(ctx, pool, "test", "open-shared-snapshot-step", ready, startRetainedModelStep{Engine: engine, issue: issue}))
	}()
	baseline := peer.next().(shimwire.ModelTotals)
	testwait.Receive(t, "the step start's sampler", samples)
	if err := testwait.Receive(t, "the planning step to start while the reply is pending", started); err != nil {
		t.Fatal(err)
	}
	peer.send(snapshot(baseline))
	awaitSample(1, 1)
	testwait.Receive(t, "the start collector to keep the first snapshot", sampled)
	run := readRun()
	start := run.StartTotals
	if run.Mark != record.RunOpen || start == nil || start.Generation != generation || start.Read == nil ||
		start.Read.Totals.Read != 1 || !slices.Equal(start.Read.Totals.Counts, []shimwire.ModelCount{{Model: model, Calls: 1}}) {
		t.Fatalf("open step %s has start %+v, want one call in the first snapshot of launch 2", run.Kept.ID, start)
	}
	client := typedPlanDispatchClient(t, board.cfg)
	writes := func() []record.StepRecord {
		t.Helper()
		readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		rows, err := pool.Query(readCtx, `select payload from outbox where issue = $1 and kind = 'step_record' and payload->>'id' = $2 order by id`, issue.Key, run.Kept.ID)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[record.StepRecord])
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	receipt := writeModelCountPlan(t, client, issue.Key, session, run, generation, writes())

	completeCall()
	awaitCall()
	engine.ReadFact(ctx, pool, intake.DispatchIssue{Key: issue.Key})
	earlier := testwait.Receive(t, "the earlier fact's sampler", samples)
	earlierRead := make(chan *record.LaunchRead, 1)
	earlier.AfterRead(key, func(_ context.Context, read *record.LaunchRead) { earlierRead <- read })
	firstRequest := peer.next().(shimwire.ModelTotals)
	if firstRequest.ID == "" || firstRequest.ID == baseline.ID {
		t.Fatalf("earlier request ID = %q, want a new request after the baseline %q", firstRequest.ID, baseline.ID)
	}
	if err := peer.writer.WriteLine([]byte("hold the daemon reader before the two queued frames")); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the daemon's reader to pause before the two frames", readerHeld)
	stale := snapshot(firstRequest)
	staleSampleAt := time.Now()
	peer.send(stale)
	thirdCallAt := completeCall()
	thirdQueuedAt := time.Now()
	if proveCoverage {
		const receiptSlack = 500 * time.Millisecond
		<-time.After(time.Until(thirdCallAt.Add(receiptSlack)))
	}
	ended := make(chan error, 1)
	go func() {
		ended <- applyResult(complete(t, ctx, pool, "complete-shared-snapshot-step", intake.HandoffComplete{Issue: issue.Key, Generation: 1,
			Role: claim.RolePlanner, Claim: planner, Entry: run.Entry.Entry, Summary: receipt.Summary,
			HandoffRecord: receipt.HandoffID, HandoffVersion: receipt.HandoffVersion, Report: receipt.Body}, engine))
	}()
	endSample := testwait.Receive(t, "the handoff's sampler to capture the end boundary", samples)
	if token := testwait.Receive(t, "the handoff to join the earlier request", joined); token != planner {
		t.Fatalf("the handoff joined %s, want %s", token, planner)
	}
	if !earlier.Boundary.Before(staleSampleAt) || !staleSampleAt.Before(thirdCallAt) || !thirdQueuedAt.Before(endSample.Boundary) {
		t.Fatalf("earlier boundary %v, worker snapshot %v, third completion %v and write %v, end boundary %v; want those in that order",
			earlier.Boundary, staleSampleAt, thirdCallAt, thirdQueuedAt, endSample.Boundary)
	}
	if err := testwait.ReceiveWithin(t, 3*time.Second, "the planning handoff to commit", "both worker frames are still queued", ended); err != nil {
		t.Fatal(err)
	}
	before := writes()
	if len(before) != 2 || before[0].StartedAt == nil || before[1].EndedAt == nil || before[1].Answers != nil {
		t.Fatalf("writes while the daemon read is held = %+v, want the start and an end with unknown answers", before)
	}
	select {
	case got := <-observed:
		t.Fatalf("the earlier request left the stream reader before the gate opened: %+v", got)
	case got := <-listener.Events():
		t.Fatalf("the daemon dispatched the third message_end while its stream reader was held: %#v", got)
	default:
	}

	releaseReader()
	staleReceipt := awaitSample(2, 2)
	thirdAnswerAt := awaitCall()
	if staleReceipt.StableSince.IsZero() || staleReceipt.StableSince.After(staleSampleAt) ||
		!staleReceipt.ObservedAt.After(endSample.Boundary) || !thirdAnswerAt.After(staleReceipt.ObservedAt) {
		t.Fatalf("stale snapshot at %v had last answer %v, end boundary %v, daemon receipt %v, and third Answered event consumed at %v",
			staleSampleAt, staleReceipt.StableSince, endSample.Boundary, staleReceipt.ObservedAt, thirdAnswerAt)
	}
	t.Logf("worker snapshot at %v, third call at %v and queued at %v, handoff boundary %v, stale receipt %v, third Answered event consumed at %v",
		staleSampleAt, thirdCallAt, thirdQueuedAt, endSample.Boundary, staleReceipt.ObservedAt, thirdAnswerAt)
	if got := testwait.Receive(t, "the earlier fact to keep its valid snapshot", earlierRead); got == nil || got.Totals.Read != 2 || !slices.Equal(got.Totals.Counts, stale.Totals.Counts) {
		t.Fatalf("the earlier fact received %+v, want its two-call snapshot", got)
	}

	type nextFrame struct {
		frame shimwire.Frame
		err   error
	}
	if err := peer.conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	fresh := make(chan nextFrame, 1)
	go func() {
		line, err := peer.lines.ReadBytes('\n')
		if err != nil {
			fresh <- nextFrame{err: err}
			return
		}
		frame, err := shimwire.Decode(line)
		fresh <- nextFrame{frame: frame, err: err}
	}()
	deadline, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var freshID string
	for remaining := 2; remaining > 0; {
		select {
		case <-sampled:
			remaining--
		case next := <-fresh:
			request, ok := next.frame.(shimwire.ModelTotals)
			if next.err != nil || !ok || request.ID == "" || request.ID == firstRequest.ID || request.ID == baseline.ID {
				t.Fatalf("fresh request = %#v (%v), want a third request with its own ID", next.frame, next.err)
			}
			freshID = request.ID
			freshSampleAt := time.Now()
			stableFor := freshSampleAt.Sub(thirdCallAt)
			peer.send(sharedSnapshotReply(t, snapshot(request), stableFor, proveCoverage))
			receipt := awaitSample(3, 3)
			latestMutation := receipt.ObservedAt.Add(-stableFor)
			if !freshSampleAt.After(thirdAnswerAt) || !receipt.ObservedAt.After(freshSampleAt) ||
				(proveCoverage && latestMutation.After(endSample.Boundary)) {
				t.Fatalf("fresh snapshot at %v, daemon receipt at %v, third Answered event consumed at %v, latest possible mutation %v for boundary %v",
					freshSampleAt, receipt.ObservedAt, thirdAnswerAt, latestMutation, endSample.Boundary)
			}
			t.Logf("fresh worker snapshot at %v, daemon receipt at %v, worker stable for %s, latest possible mutation %v",
				freshSampleAt, receipt.ObservedAt, stableFor, latestMutation)
		case <-deadline.Done():
			t.Fatalf("the two facts did not finish sampling on launch 2, fresh request ID %q", freshID)
		}
	}

	settled := writes()
	runner := &outbox{dispatch: client}
	for _, write := range settled[1:] {
		if err := runner.publishStepRecord(ctx, record.OutboxRow{Issue: issue.Key, Kind: record.OutboxKindStepRecord}, write); err != nil {
			t.Fatal(err)
		}
	}
	published, err := board.readSteps()
	place := run.Ref.Place()
	got := published.find(place.Kind, place.Place, 1)
	if err != nil || got.ID != run.Kept.ID || got.EndedAt == nil || got.Agent != string(planner) || got.Generation != issue.Generation {
		t.Fatalf("read the exact ended planning step %s: %+v, error %v", run.Kept.ID, got, err)
	}
	if proveCoverage {
		want := []stepAnswerRead{{Model: model, Calls: 2}}
		if got.Answers == nil || !slices.Equal(*got.Answers, want) {
			t.Fatalf("step %s published %s, want %v from a fresh generation 2 snapshot at 3 calls (fresh request ID %q)",
				got.ID, showBoundaryAnswers(got.Answers), want, freshID)
		}
		if len(settled) != 3 || settled[2].Answers == nil || !slices.Equal(*settled[2].Answers, []record.ModelCalls{{Model: model, Calls: 2}}) {
			t.Fatalf("step %s kept %d writes, want the start, end, and one two-call amendment", got.ID, len(settled))
		}
	} else if len(settled) != 2 || got.Answers != nil {
		t.Fatalf("legacy stream published %s after %d step writes, want the ended step to keep unknown answers without a covering snapshot (fresh request ID %q)",
			showBoundaryAnswers(got.Answers), len(settled), freshID)
	}
	if freshID == "" {
		t.Fatal("the handoff never requested a fresh snapshot on the authenticated generation 2 stream")
	}
}

func sharedSnapshotReply(t *testing.T, reply shimwire.ModelTotalsResult, stableFor time.Duration, proveCoverage bool) shimwire.Frame {
	t.Helper()
	if !proveCoverage {
		return reply
	}
	encoded, err := json.Marshal(struct {
		Type           string           `json:"type"`
		ID             string           `json:"id"`
		OK             bool             `json:"ok"`
		Totals         *shimwire.Totals `json:"totals"`
		StableForNanos int64            `json:"stableForNanos"`
	}{Type: reply.FrameType(), ID: reply.ID, OK: reply.OK, Totals: reply.Totals, StableForNanos: stableFor.Nanoseconds()})
	if err != nil {
		t.Fatal(err)
	}
	return shimwire.Raw{Type: reply.FrameType(), JSON: encoded}
}
