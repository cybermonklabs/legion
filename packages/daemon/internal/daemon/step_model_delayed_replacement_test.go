package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type delayedReplacementTotalsConn struct {
	*stream.Conn
	received chan<- eventProgressResponse
	release  <-chan struct{}
}

func (c delayedReplacementTotalsConn) ModelTotals(ctx context.Context) (runtime.LaunchTotals, error) {
	totals, err := c.Conn.ModelTotals(ctx)
	if err == nil && totals.Totals.Read == 1 {
		return totals, nil
	}
	c.received <- eventProgressResponse{totals: totals, err: err}
	select {
	case <-c.release:
		return totals, err
	case <-ctx.Done():
		return runtime.LaunchTotals{}, ctx.Err()
	}
}

func TestAnEndedStepCountsADelayedReplyFromItsReplacedLaunch(t *testing.T) {
	t.Parallel()
	checkDelayedReplyFromReplacedLaunch(t, nil)
}

func TestTheProvisionalEndPublishesTheOriginalLaunchsStepBoundariesAndCounts(t *testing.T) {
	t.Parallel()
	checkDelayedReplyFromReplacedLaunch(t, newHistoricalStepReader(t))
}

func checkDelayedReplyFromReplacedLaunch(t *testing.T, board *stepRecordsRig) {
	t.Helper()
	ctx := t.Context()
	const model, replacementModel = "fixture/planner", "fixture/replacement"
	issue := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Project: "LEGION", Title: "Delayed end sample",
		Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1,
		Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo}
	if board != nil {
		issue.Key, issue.Tree, issue.Project, issue.Title = board.key, board.key, board.cfg.Project, board.title
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		t.Fatal(err)
	}
	base := newOwnerBase(t)
	pool, records := base.pool, base.records
	pool.UseProject(issue.Project)
	planner, err := claim.NewToken(project, issue.Key, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	original := record.LaunchKey{Claim: planner, Generation: 2}
	replacement := record.LaunchKey{Claim: planner, Generation: 3}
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
	walk := newTotalsWalk(t, nil)
	walk.sup.ctx, walk.sup.store, walk.sup.log = ctx, st, jsonLogger(walk.logs)
	walk.w.pool, walk.w.records, walk.w.totalsClock = pool, records, &heldClock{}
	activate := func(key record.LaunchKey) {
		t.Helper()
		c := supervise.Claim{Token: key.Claim, Project: project, Issue: issue.Key, Tree: issue.Key,
			Role: claim.RolePlanner, State: supervise.StateWorking, Generation: key.Generation, ServingGeneration: 1,
			Session: "ses-delayed-end", SessionFile: "/tmp/ses-delayed-end.jsonl", Locator: &runtime.Locator{
				Runtime: runtime.RuntimeTmux, Claim: key.Claim, Incarnation: fmt.Sprintf("4242:%d", key.Generation),
				Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"},
			}}
		if _, err := st.PutClaim(ctx, c); err != nil {
			t.Fatalf("keep launch %v as the live planner: %v", key, err)
		}
		machine, err := supervise.NewMachine(ctx, supervise.Deps{Clock: &heldClock{}, Runtime: fake.NewRuntime(), Log: walk.sup.log,
			Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
			Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
			PluginContract: 24, RefreshGate: supervise.NewRefreshGate(0)}, c)
		if err != nil {
			t.Fatalf("load the planner's live launch %v: %v", key, err)
		}
		walk.sup.members.Store(planner, &member{machine: machine})
	}
	activate(original)
	boot := func(generation uint64) string { return fmt.Sprintf("delayed-replacement-fixture-%d", generation) }
	listener, err := stream.Listen(ctx, "tcp://127.0.0.1:0", func(token string) (claim.Token, uint64, bool, bool, error) {
		for _, key := range []record.LaunchKey{original, replacement} {
			if token == boot(key.Generation) {
				return key.Claim, key.Generation, false, true, nil
			}
		}
		return "", 0, false, false, nil
	}, stream.Options{RPCTimeout: 15 * time.Second, Log: quietLogger(), NegotiateModelTotalsOnConnect: true})
	if err != nil {
		t.Fatal(err)
	}
	connect := func(key record.LaunchKey) (*shim, *stream.Conn) {
		t.Helper()
		peer := dialHelloUntilAcked(t, listener.Addr(), shimwire.Hello2{BootToken: boot(key.Generation), ModelTotals: true})
		if got := testwait.Receive(t, "the authenticated worker stream", listener.Events()); got != (stream.Hello{Claim: key.Claim, Generation: key.Generation}) {
			t.Fatalf("worker registration = %#v, want %v", got, key)
		}
		conn, ok := listener.Conn(key.Claim)
		if !ok || conn.(*stream.Conn).Generation() != key.Generation {
			t.Fatalf("there is no authenticated connection for %v", key)
		}
		negotiation := peer.next().(shimwire.NegotiateProtocol)
		peer.send(shimwire.Response{ID: negotiation.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		if err := conn.(*stream.Conn).Negotiate(ctx); err != nil {
			t.Fatal(err)
		}
		return peer, conn.(*stream.Conn)
	}
	peer, conn := connect(original)
	received := make(chan eventProgressResponse, 1)
	replyGate, endGate := make(chan struct{}), make(chan struct{})
	releaseReply := sync.OnceFunc(func() { close(replyGate) })
	releaseEnd := sync.OnceFunc(func() { close(endGate) })
	defer releaseReply()
	defer releaseEnd()
	walk.sup.deps.Conns = totalsConnLookup(func(token claim.Token) (runtime.Conn, bool) {
		current, ok := listener.Conn(token)
		if current == conn {
			return delayedReplacementTotalsConn{Conn: conn, received: received, release: replyGate}, true
		}
		return current, ok
	})
	finished := make(chan workflow.FactReads, 2)
	walk.w.totalsRead = func(_ []claim.Token, reads workflow.FactReads) { finished <- reads }
	endSampler := make(chan workflow.FactTotals, 1)
	var subscriptions []record.LaunchKey
	holdEnd := false
	engine := workflow.New(records, workflow.Config{Project: issue.Project, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), FinalWriteCovers: walk.w.finalWriteCovers,
		ReadTotals: func(issue string, find workflow.FactAgents) *workflow.FactTotals {
			sample := walk.w.collectFactTotals(issue, find)
			if holdEnd {
				endSampler <- *sample
				afterRead := sample.AfterRead
				sample.AfterRead = func(key record.LaunchKey, use func(context.Context, *record.LaunchRead)) {
					subscriptions = append(subscriptions, key)
					afterRead(key, use)
				}
				<-endGate
			}
			return sample
		}}, walk.sup.log, workflowtest.Core)
	answer := func(peer *shim, key record.LaunchKey, model string) {
		t.Helper()
		message := fmt.Sprintf(`{"type":"message_end","message":{"role":"assistant","provider":"fixture","model":%q,"stopReason":"stop"}}`, model)
		peer.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(message)})
		got := testwait.Receive(t, "the authenticated model call", listener.Events())
		done, ok := got.(stream.Answered)
		if !ok || done.Claim != key.Claim || done.Generation != key.Generation || done.Provider != "fixture" || done.Model != model {
			t.Fatalf("model call = %#v, want %q for %v", got, model, key)
		}
	}
	totals := func(sequence, calls uint64, model string) shimwire.Totals {
		return shimwire.Totals{Read: sequence, SetModel: model, Counts: []shimwire.ModelCount{{Model: model, Calls: calls}}}
	}
	requestOf := func(peer *shim) shimwire.ModelTotals {
		t.Helper()
		request, ok := peer.next().(shimwire.ModelTotals)
		if !ok || request.ID == "" {
			t.Fatal("the worker did not receive a model totals request")
		}
		return request
	}
	respond := func(peer *shim, request shimwire.ModelTotals, value shimwire.Totals) {
		t.Helper()
		peer.send(shimwire.ModelTotalsResult{ID: request.ID, OK: true, Totals: &value})
	}
	checkFact := func(result intake.Result, err error) error {
		if err == nil && (result.Refusal != nil || result.Unspent || result.Duplicate) {
			return fmt.Errorf("the retained planning fact did not apply: %+v", result)
		}
		return err
	}

	answer(peer, original, "planner")
	started := make(chan error, 1)
	go func() {
		started <- checkFact(intake.ApplyFact(ctx, pool, "test", "start-delayed-end-step", intake.ClaimReady{
			Issue: issue.Key, Role: claim.RolePlanner, Launch: original.Generation,
		}, startRetainedModelStep{Engine: engine, issue: issue}))
	}()
	startRequest := requestOf(peer)
	if err := testwait.Receive(t, "the original step start to commit", started); err != nil {
		t.Fatal(err)
	}
	respond(peer, startRequest, totals(1, 1, model))
	testwait.Receive(t, "the start sample to be kept", finished)
	run, err := store.ReadOnly(ctx, pool, "read the original open planning run", func(ctx context.Context, tx pgx.Tx) (record.Run, error) {
		run, _, err := records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, planner)
		return run, err
	})
	if err != nil || run.Kept.ID == "" || run.Mark != record.RunOpen || run.Claim != planner || run.StartTotals == nil ||
		run.StartTotals.Generation != original.Generation || run.StartTotals.Read == nil || run.StartTotals.Read.Totals.Read != 1 ||
		!slices.Equal(run.StartTotals.Read.Totals.Counts, totals(1, 1, model).Counts) {
		t.Fatalf("original run = %+v, error %v, want the open generation-2 run with its one-call start", run, err)
	}
	writes := func() []record.StepRecord {
		t.Helper()
		rows, err := pool.Query(ctx, `select payload from outbox where issue = $1 and kind = 'step_record' and payload->>'id' = $2 order by id`, issue.Key, run.Kept.ID)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[record.StepRecord])
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	handoff := intake.HandoffComplete{
		Issue: issue.Key, Generation: issue.Generation, Role: claim.RolePlanner, Claim: planner, Entry: run.Entry.Entry,
		Summary: "Planned.", HandoffRecord: "planner-report", HandoffVersion: 1, Session: "ses-delayed-end",
	}
	runner := &outbox{}
	if board != nil {
		client := typedPlanDispatchClient(t, board.cfg)
		runner.dispatch = client
		receipt := writeModelCountPlan(t, client, issue.Key, handoff.Session, run, original.Generation, writes())
		handoff.Summary, handoff.HandoffRecord, handoff.HandoffVersion, handoff.Report =
			receipt.Summary, receipt.HandoffID, receipt.HandoffVersion, receipt.Body
	}

	answer(peer, original, "planner")
	answer(peer, original, "planner")
	holdEnd = true
	ended := make(chan error, 1)
	go func() {
		ended <- checkFact(complete(t, ctx, pool, "end-delayed-replacement-step", handoff, engine))
	}()
	sample := testwait.Receive(t, "the handoff to capture its model totals boundary before writing", endSampler)
	respond(peer, requestOf(peer), totals(3, 3, model))
	held := testwait.Receive(t, "the worker stream to authenticate the covering three-call reply before returning it to the collector", received)
	if held.err != nil || held.totals.Generation != original.Generation || held.totals.Totals.Read != 3 ||
		!slices.Equal(held.totals.Totals.Counts, totals(3, 3, model).Counts) || !held.totals.Covers(sample.Boundary) {
		t.Fatalf("held reply = %+v, want a covering generation-2 read of three calls for %v", held, sample.Boundary)
	}
	checkLive := func(key record.LaunchKey) {
		t.Helper()
		var generation uint64
		err := pool.QueryRow(ctx, `select generation from claims where token = $1 and locator is not null`, string(key.Claim)).Scan(&generation)
		if err != nil || generation != key.Generation {
			t.Fatalf("claim %s has live generation %d, error %v, want %d", key.Claim, generation, err, key.Generation)
		}
	}
	checkLive(original)

	answer(peer, original, "planner")
	peer.send(shimwire.ModelTotalsFinal{Totals: totals(4, 4, model)})
	finalEvent := testwait.Receive(t, "the original worker's post-boundary final", listener.Events())
	final, ok := finalEvent.(stream.FinalTotals)
	if !ok || final.Claim != original.Claim || final.Generation != original.Generation || final.Totals.Read != 4 ||
		!slices.Equal(final.Totals.Counts, totals(4, 4, model).Counts) {
		t.Fatalf("final = %#v, want generation 2's four-call final", finalEvent)
	}
	finalRead := record.LaunchRead{Totals: final.Totals, At: final.ObservedAt, StableSince: final.StableSince}
	if !finalRead.StableSince.After(held.totals.ObservedAt) || finalRead.FinalCovers(sample.Boundary) {
		t.Fatalf("final = %+v, want a final stable only after the covering receipt %v and the end boundary %v",
			finalRead, held.totals.ObservedAt, sample.Boundary)
	}
	supervision := &supervision{supervisor: walk.sup, log: walk.sup.log, finalKept: engine.CountLateFinal}
	if !supervision.writeFinal(final, original, finalRead, "", walk.sup.finals.begin(original, finalRead)) {
		t.Fatal("the original launch's final did not commit")
	}
	supervision.countLateFinal(original)
	if err := peer.conn.Close(); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the original stream to close", listener.Events()); got != (stream.Closed{Claim: planner}) {
		t.Fatalf("stream close = %#v, want the original planner", got)
	}
	activate(replacement)
	nextPeer, nextConn := connect(replacement)
	answer(nextPeer, replacement, "replacement")
	nextReply := make(chan eventProgressResponse, 1)
	go func() {
		totals, err := nextConn.ModelTotals(ctx)
		nextReply <- eventProgressResponse{totals: totals, err: err}
	}()
	respond(nextPeer, requestOf(nextPeer), totals(1, 1, replacementModel))
	next := testwait.Receive(t, "the replacement worker's own one-call observation", nextReply)
	if next.err != nil || next.totals.Generation != replacement.Generation || !next.totals.StableSince.After(sample.Boundary) ||
		!slices.Equal(next.totals.Totals.Counts, totals(1, 1, replacementModel).Counts) {
		t.Fatalf("replacement reply = %+v, want one model call after the boundary %v", next, sample.Boundary)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.KeepRead(ctx, tx, replacement, record.LaunchRead{Totals: next.totals.Totals, At: next.totals.ObservedAt})
	}); err != nil {
		t.Fatal(err)
	}
	checkLive(replacement)
	releaseEnd()
	if err := testwait.Receive(t, "the original handoff to commit while its reply is still held", ended); err != nil {
		t.Fatal(err)
	}
	before := writes()
	if len(before) != 2 || before[0].StartedAt == nil || before[1].EndedAt == nil || before[1].Answers != nil ||
		before[1].Agent != string(original.Claim) || before[1].Generation != issue.Generation {
		t.Fatalf("step writes before releasing the reply = %+v, want the start and committed unknown end of the original run", before)
	}
	if sampled, _ := sample.Snapshot(); len(sampled) != 0 {
		t.Fatalf("the collector saw samples before the return gate opened: %+v", sampled)
	}
	var published stepRecordRead
	var publish func(record.StepRecord) stepRecordRead
	if board != nil {
		var late record.LateCount
		if err := pool.QueryRow(ctx, `select count from step_late_counts where issue = $1 and id = $2 and agent = $3`,
			issue.Key, run.Kept.ID, string(planner)).Scan(&late); err != nil {
			t.Fatal(err)
		}
		wantRead := record.AwaitedEnd{Generation: original.Generation, LiveReadOnly: true}
		if late.AwaitRead == nil || *late.AwaitRead != wantRead || !late.EndBoundary.Equal(sample.Boundary) ||
			!late.StartReadAt.Equal(run.StartTotals.Read.At) || len(late.Spans) != 1 || late.Spans[0].End != nil {
			t.Fatalf("provisional end = %+v, want the original launch's live read at the step end boundary", late)
		}
		publish = func(write record.StepRecord) stepRecordRead {
			t.Helper()
			if err := runner.publishStepRecord(ctx, record.OutboxRow{Issue: issue.Key, Kind: record.OutboxKindStepRecord}, write); err != nil {
				t.Fatal(err)
			}
			history, err := board.readSteps()
			if err != nil {
				t.Fatal(err)
			}
			for _, step := range history.records() {
				if step.ID == run.Kept.ID {
					return step
				}
			}
			t.Fatalf("Dispatch did not return the retained step %s", run.Kept.ID)
			return stepRecordRead{}
		}
		published = publish(before[1])
		if published.ID != run.Kept.ID || published.StartedAt == nil || published.EndedAt == nil ||
			!published.StartedAt.Equal(*before[0].StartedAt) || !published.EndedAt.Equal(*before[1].EndedAt) ||
			published.Answers != nil {
			t.Fatalf("Dispatch before the covering reply = %+v, want the original boundaries and unknown answers", published)
		}
	}

	callback := make(chan *record.LaunchRead, 1)
	sample.AfterRead(original, func(_ context.Context, read *record.LaunchRead) { callback <- read })
	releaseReply()
	read := testwait.Receive(t, "the covering generation-2 callback after the unknown end committed", callback)
	if read == nil || read.Totals.Read != 3 || !slices.Equal(read.Totals.Counts, totals(3, 3, model).Counts) {
		t.Fatalf("the delayed callback got %+v, want the covering generation-2 read of three calls", read)
	}
	collected := testwait.Receive(t, "the end collector and its callbacks to finish", finished)
	if len(collected) != 1 || collected[original].Totals.Read != 3 {
		t.Fatalf("the end collector returned %+v, want only the original launch's covering three-call sample", collected)
	}
	after := writes()
	want := []record.ModelCalls{{Model: model, Calls: 2}}
	if len(after) != 3 || after[2].EndedAt != nil || after[2].Agent != string(original.Claim) || after[2].Generation != issue.Generation ||
		after[2].Answers == nil || !slices.Equal(*after[2].Answers, want) {
		t.Fatalf("after the covering generation-2 callback, writes = %+v and workflow subscriptions = %v, want one amendment with %v", after, subscriptions, want)
	}
	if board != nil {
		got := publish(after[2])
		incumbentCalls := int64(read.Totals.Counts[0].Calls - run.StartTotals.Read.Totals.Counts[0].Calls)
		want := []stepAnswerRead{{Model: model, Calls: incumbentCalls}}
		if got.ID != published.ID || got.Agent != published.Agent || got.Generation != published.Generation ||
			got.StartedAt == nil || !got.StartedAt.Equal(*published.StartedAt) ||
			got.EndedAt == nil || !got.EndedAt.Equal(*published.EndedAt) ||
			got.Result != published.Result || got.SetModel != model || got.Answers == nil || !slices.Equal(*got.Answers, want) {
			t.Fatalf("Dispatch after the covering reply = %+v, want the same ended step with %v from the original launch's start and end reads", got, want)
		}
	}
	if slices.Contains(subscriptions, replacement) {
		t.Errorf("the original step subscribed to generation 3's observations: %v", subscriptions)
	}
	var remaining int
	if err := pool.QueryRow(ctx, `select count(*) from step_late_counts where issue = $1 and id = $2`, issue.Key, run.Kept.ID).
		Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("the amended step %s left %d deferred counts, error %v, want none", run.Kept.ID, remaining, err)
	}
}
