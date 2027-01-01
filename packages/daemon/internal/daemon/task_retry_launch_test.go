package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const taskRetryHold = 3 * time.Second

const taskRetryStart = 90 * time.Second

const taskRetryLegacyRestart = "api: a retry restarted a phase"

const taskRetryStopHeld = "outbox start at or before its claim's stop; finished without acting"

const taskRetryRowWaits = "outbox row waits"

const taskRetryDeliveryPending = "a delivery is already pending"

const taskRetryAtStopFence = "stop fence"

const taskRetryAtStartRecord = "start record"

const taskRetryAtStartCut = "start cut"

const taskRetryAtProcessStart = "process start"

const taskRetryAtTaskSnapshot = "task snapshot"

const taskRetryAnotherAgent = "is another agent's"

const taskRetryStartCut = "supervise: cancelling the start in flight"

type taskRetryHeldRows struct {
	mu    sync.Mutex
	held  map[int64]bool
	gates map[taskRetryGateKey]taskRetryGate
}

type taskRetryGateKey struct {
	row   int64
	where string
}

type taskRetryGate struct {
	reached chan struct{}
	release chan struct{}
}

func (h *taskRetryHeldRows) holds(row record.OutboxRow) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.held[row.ID]
}

func (h *taskRetryHeldRows) release(id int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.held[id] = false
}

func (h *taskRetryHeldRows) gate(t *testing.T, where string, id int64) (<-chan struct{}, func()) {
	t.Helper()
	gate, once := taskRetryGate{reached: make(chan struct{}), release: make(chan struct{})}, &sync.Once{}
	h.mu.Lock()
	h.gates[taskRetryGateKey{row: id, where: where}] = gate
	h.mu.Unlock()
	open := func() { once.Do(func() { close(gate.release) }) }
	t.Cleanup(open)
	return gate.reached, open
}

func (h *taskRetryHeldRows) wait(ctx context.Context, where string, row record.OutboxRow) {
	key := taskRetryGateKey{row: row.ID, where: where}
	h.mu.Lock()
	gate, gated := h.gates[key]
	delete(h.gates, key)
	h.mu.Unlock()
	if !gated {
		return
	}
	close(gate.reached)
	select {
	case <-gate.release:
	case <-ctx.Done():
	}
}

func (h *taskRetryHeldRows) passedStop(ctx context.Context, row record.OutboxRow) {
	h.wait(ctx, taskRetryAtStopFence, row)
}

func (h *taskRetryHeldRows) beforeRecord(ctx context.Context, row record.OutboxRow) {
	h.wait(ctx, taskRetryAtStartRecord, row)
}

func (h *taskRetryHeldRows) beforeCut(ctx context.Context, request supervise.RequestEnd) {
	if strings.Contains(request.Reason, taskRetryAnotherAgent) {
		h.wait(ctx, taskRetryAtStartCut, record.OutboxRow{})
	}
}

func (h *taskRetryHeldRows) beforeProcess(ctx context.Context, _ supervise.Claim) {
	h.wait(ctx, taskRetryAtProcessStart, record.OutboxRow{})
}

type taskRetryFront struct {
	proxy *httputil.ReverseProxy
	url   string

	mu      sync.Mutex
	reads   int
	match   func(*http.Request) bool
	entered chan struct{}
	release chan struct{}
	once    *sync.Once
}

func newTaskRetryFront(t *testing.T, to string) *taskRetryFront {
	t.Helper()
	target, err := url.Parse(to)
	if err != nil {
		t.Fatalf("read the task work front's address %q: %v", to, err)
	}
	f := &taskRetryFront{proxy: httputil.NewSingleHostReverseProxy(target)}
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)
	t.Cleanup(f.releaseHeld)
	f.url = server.URL
	return f
}

func (f *taskRetryFront) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	if strings.HasSuffix(r.URL.Path, "/workflow") {
		f.reads++
	}
	holds := f.match != nil && f.match(r)
	entered, release := f.entered, f.release
	if holds {
		f.match = nil
	}
	f.mu.Unlock()
	if holds {
		close(entered)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}
	f.proxy.ServeHTTP(w, r)
}

func (f *taskRetryFront) hold(match func(*http.Request) bool) (<-chan struct{}, func()) {
	entered, release, once := make(chan struct{}), make(chan struct{}), &sync.Once{}
	f.mu.Lock()
	f.match, f.entered, f.release, f.once = match, entered, release, once
	f.mu.Unlock()
	return entered, func() { once.Do(func() { close(release) }) }
}

func (f *taskRetryFront) releaseHeld() {
	f.mu.Lock()
	release, once := f.release, f.once
	f.match = nil
	f.mu.Unlock()
	if once != nil {
		once.Do(func() { close(release) })
	}
}

func (f *taskRetryFront) passes() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

func taskRetryLaunchBind(launch uint64) func(*http.Request) bool {
	return func(r *http.Request) bool {
		return r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, fmt.Sprintf("/launches/%d", launch))
	}
}

type taskRetryRig struct {
	*pauseDaemonRig
	issue   string
	token   claim.Token
	front   *taskRetryFront
	rows    *taskRetryHeldRows
	took    claim.TaskLaunch
	binding string
	spawned int
}

func newTaskRetryRig(t *testing.T) *taskRetryRig {
	t.Helper()
	return newTaskRetryRigOf(t, func(*supervise.Claim) {})
}

func newTaskRetryRigOf(t *testing.T, tune func(*supervise.Claim)) *taskRetryRig {
	t.Helper()
	p := newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.AdmissionCap = 8
		cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = 1200, 1
	})
	r := &taskRetryRig{pauseDaemonRig: p, issue: p.issue(1), rows: &taskRetryHeldRows{held: map[int64]bool{}, gates: map[taskRetryGateKey]taskRetryGate{}}}
	r.token = p.token(r.issue, claim.RoleImplementer)
	root := p.root(r.issue, phase.Implementing)
	root.LastDispatchSeq = pauseTaskWorkRevision
	worker := inIssueWorkspace(p.running(r.issue, claim.RoleImplementer, supervise.StateIdle))
	tune(&worker)
	p.seed(root, worker)
	work := p.taskWork()
	work.give(r.issue, claim.RoleImplementer)
	r.front = newTaskRetryFront(t, p.cfg.DispatchURL)
	p.cfg.DispatchURL = r.front.url
	p.o.holdOutbox, p.o.passedStartStop, p.o.beforeStartRecord = r.rows.holds, r.rows.passedStop, r.rows.beforeRecord
	p.o.beforeStartCut, p.o.beforeProcessStart = r.rows.beforeCut, r.rows.beforeProcess
	p.o.beforeTaskSnapshot = r.beforeTaskSnapshot
	p.boot()
	p.eventually("the boot to bind the implementer of "+r.issue+" to the launch of its task", func() bool {
		c := p.claim(r.token)
		if c.Pending == nil || c.Pending.TaskLaunch == nil || !work.bound(r.issue, c.Session) {
			return false
		}
		r.took, r.binding = *c.Pending.TaskLaunch, c.Pending.ID
		return true
	})
	r.spawned = r.launches()
	return r
}

func (r *taskRetryRig) beforeTaskSnapshot(ctx context.Context, issue string) {
	if issue == r.issue {
		r.rows.wait(ctx, taskRetryAtTaskSnapshot, record.OutboxRow{})
	}
}

func (r *taskRetryRig) holdTaskReconcile() func() {
	r.t.Helper()
	entered, release := r.rows.gate(r.t, taskRetryAtTaskSnapshot, 0)
	r.cueTaskReconcile(pauseTaskWorkRevision - 1)
	testwait.Receive(r.t, "the issue worker to wait before reading the workflow of "+r.issue, entered)
	return release
}

func (r *taskRetryRig) cueTaskReconcile(revision int64) func() {
	r.t.Helper()
	js, err := jetstream.New(testnats.Connect(r.t, r.cfg.NatsURLs[0]))
	if err != nil {
		r.t.Fatalf("open the broker for the workflow cue of %s: %v", r.issue, err)
	}
	event := busEvent{ID: revision, Key: r.issue, Type: "workflow.task.changed", Seq: revision,
		Actor: busPerson, Payload: map[string]any{"task": r.took.Task}, At: r.clock.Now()}
	raw := event.raw()
	r.board.storeEvent(r.issue, event.ID, raw)
	subject := dispatchSubject(r.issue, event.Type)
	envelope, err := json.Marshal(dispatchEnvelope(subject, event.ID, raw))
	if err != nil {
		r.t.Fatalf("encode the workflow cue of %s: %v", r.issue, err)
	}
	ack, err := js.Publish(testwait.Context(r.t), subject, envelope)
	if err != nil {
		r.t.Fatalf("publish the workflow cue of %s: %v", r.issue, err)
	}
	return func() { dispatchHandled(r.t, js, r.cfg.Project, ack.Sequence) }
}

func (r *taskRetryRig) launchesOfTask() []store.SavedTaskLaunch {
	r.t.Helper()
	all, err := r.st.TaskLaunches(r.ctx, r.took.Issue, r.took.Task)
	if err != nil {
		r.t.Fatalf("read the launches of the %s task of %s: %v", r.took.Task, r.took.Issue, err)
	}
	return all
}

func (r *taskRetryRig) latest() store.SavedTaskLaunch {
	r.t.Helper()
	var last store.SavedTaskLaunch
	for _, l := range r.launchesOfTask() {
		if l.Attempt == r.took.Attempt && l.Launch >= last.Launch {
			last = l
		}
	}
	return last
}

func (r *taskRetryRig) first() store.SavedTaskLaunch {
	r.t.Helper()
	for _, l := range r.launchesOfTask() {
		if l.TaskLaunch == r.took {
			return l
		}
	}
	return store.SavedTaskLaunch{}
}

func (r *taskRetryRig) launches() int { return len(r.rt.launchesOf(r.token)) }

func (r *taskRetryRig) phaseStarts() int {
	return r.count(`select count(*) from outbox where issue = $1 and kind = $2 and payload->>'op' = 'start'`,
		r.issue, string(record.OutboxKindSupervise))
}

func (r *taskRetryRig) say(what string) string {
	c := r.claim(r.token)
	l := r.latest()
	return fmt.Sprintf("%s: %s stands %s, generation %d, process %+v, stop mark %d at last start row %d, delivery %+v; "+
		"the latest launch of its task is %d (binding %s, ended %v, process generation %d); it made %d runtime launches in all; "+
		"%d phase start rows wait in the outbox after %d task reads", what, r.token, c.State, c.Generation, c.Locator,
		c.StoppedStartRow, c.LastStartRow, c.Pending, l.Launch, l.BindingID, l.EndedAt, l.ProcessGeneration, r.launches(),
		r.phaseStarts(), r.front.passes())
}

func (r *taskRetryRig) queueStart() int64 {
	r.t.Helper()
	return r.queueStartOf(record.SuperviseRequest{Op: "start", Tree: r.issue, Role: claim.RoleImplementer,
		Claim: r.token, Generation: 1})
}

func (r *taskRetryRig) queueStartOf(request record.SuperviseRequest) int64 {
	r.t.Helper()
	row := mustOutboxRow(r.t, r.issue, request, r.clock.Now())
	var id int64
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if id, err = r.records.EnqueueID(ctx, tx, row); err != nil {
			return err
		}
		r.rows.mu.Lock()
		r.rows.held[id] = true
		r.rows.mu.Unlock()
		return nil
	}); err != nil {
		r.t.Fatalf("queue a start of %s: %v", r.token, err)
	}
	return id
}

func (r *taskRetryRig) rowRan(id int64) bool {
	if r.count(`select count(*) from outbox where id = $1`, id) == 0 {
		return true
	}
	for _, line := range r.lines(taskRetryRowWaits) {
		if row, ok := line["row"].(float64); ok && int64(row) == id {
			return true
		}
	}
	return false
}

func (r *taskRetryRig) stop(why string) supervise.Claim {
	r.t.Helper()
	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.token)+"/stop", nil, true); status/100 != 2 {
		r.t.Fatalf("the operator's stop of %s = %d; body %s", r.token, status, body)
	}
	stopped := r.awaitState(r.token, supervise.StateQueued, why)
	if stopped.Locator != nil || !stopped.StopHolds() {
		r.t.Fatalf("the operator's stop of %s did not stand. %s; want it queued with no process and the stop mark holding",
			r.token, r.say("after the stop"))
	}
	return stopped
}

func (r *taskRetryRig) retry(what string) {
	r.t.Helper()
	mark, queued := r.mark(), r.phaseStarts()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.token)+"/retry", nil, true)
	if status != http.StatusAccepted {
		r.t.Fatalf("%s: the operator's retry of %s = %d; body %s, want 202. %s", what, r.token, status, body, r.say("after the retry"))
	}
	legacy := len(r.linesAfter(mark, taskRetryLegacyRestart))
	if legacy == 0 && r.phaseStarts() == queued {
		return
	}
	refused := testwait.Holds(taskRetryStart, testwait.Poll, func() bool {
		for _, line := range r.linesAfter(mark, taskRetryRowWaits) {
			if failure, ok := line["error"].(string); ok && strings.Contains(failure, taskRetryDeliveryPending) {
				return true
			}
		}
		return false
	})
	if made := r.launches() - r.spawned; made != 0 {
		r.t.Fatalf("%s: the retry of %s restarted its phase the legacy way %d times, and the runtime started %d processes. %s; "+
			"want the retry to give the task back to its reconcile", what, r.token, legacy, made, r.say("after the retry"))
	}
	if !refused {
		r.t.Fatalf("%s: the retry of %s restarted its phase the legacy way %d times, leaving %d phase start rows (%d before it), and no refusal "+
			"of that start's delivery was seen in %s. %s; want the retry to give the task back to its reconcile",
			what, r.token, legacy, r.phaseStarts(), queued, taskRetryStart, r.say("after the retry"))
	}
	r.t.Fatalf("%s: the operator's retry of %s answered %d and no physical restart followed: it restarted its phase the legacy way %d times, "+
		"the runtime started 0 processes, and the supervisor refused the legacy start's delivery (%q) while the worker holds its task launch. %s; "+
		"want the retry to give the task back to its reconcile, which retires launch %d and starts launch %d",
		what, r.token, status, legacy, taskRetryDeliveryPending, r.say("after the retry"), r.took.Launch, r.took.Launch+1)
}

func (r *taskRetryRig) retryPastRow(waiting int64) {
	r.t.Helper()
	mark, queued := r.mark(), r.phaseStarts()
	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.token)+"/retry", nil, true); status != http.StatusAccepted {
		r.t.Fatalf("the operator's retry of %s = %d; body %s, want 202. %s", r.token, status, body, r.say("after the retry"))
	}
	if legacy := len(r.linesAfter(mark, taskRetryLegacyRestart)); legacy != 0 || r.phaseStarts() != queued {
		r.t.Fatalf("the retry of %s restarted its phase the legacy way %d times, leaving %d phase start rows (%d before it), while the row %d "+
			"waits in the claim's outbox lane. %s; want the retry to give the task back to its reconcile",
			r.token, legacy, r.phaseStarts(), queued, waiting, r.say("after the retry"))
	}
}

func (r *taskRetryRig) awaitNext(what string) (store.SavedTaskLaunch, supervise.Claim) {
	r.t.Helper()
	if !testwait.Holds(taskRetryStart, testwait.Poll, func() bool {
		c := r.claim(r.token)
		return r.latest().Launch > r.took.Launch && r.launches() > r.spawned && c.Locator != nil
	}) {
		r.t.Fatalf("%s: the operator's retry of %s started nothing in %s. %s; want it to retire launch %d and start launch %d through its task",
			what, r.token, taskRetryStart, r.say("after the retry"), r.took.Launch, r.took.Launch+1)
	}
	next, c := r.latest(), r.claim(r.token)
	if made := r.launches() - r.spawned; made != 1 || next.Launch != r.took.Launch+1 || next.Claim != r.token ||
		next.BindingID == r.binding || r.first().EndedAt == nil || next.EndedAt != nil || next.ProcessGeneration != c.Generation {
		r.t.Fatalf("%s: the retry of %s did not start exactly one next launch of its task over the ended launch %d. %s; "+
			"want one runtime launch, launch %d of the same attempt with a binding of its own, and the worker running it at its process generation",
			what, r.token, r.took.Launch, r.say("after the retry"), r.took.Launch+1)
	}
	return next, c
}

func (r *taskRetryRig) keeps(next store.SavedTaskLaunch, successor supervise.Claim) bool {
	c := r.claim(r.token)
	return r.launches()-r.spawned == 1 && r.latest().Launch == next.Launch && c.Generation == successor.Generation &&
		c.Locator != nil && c.Locator.Incarnation == successor.Locator.Incarnation && c.State != supervise.StateQueued &&
		r.latest().BindingID == next.BindingID && r.latest().EndedAt == nil && r.latest().ProcessGeneration == successor.Generation &&
		len(taskRetryStopsOf(r, successor.Locator.Incarnation)) == 0
}

func taskRetryStopsOf(r *taskRetryRig, incarnation string) []string {
	var named []string
	for _, call := range r.rt.CallsOf("Stop") {
		if call.Locator.Incarnation == incarnation {
			named = append(named, call.Method)
		}
	}
	for _, call := range r.rt.CallsOf("Release") {
		if call.Released.Locator != nil && call.Released.Locator.Incarnation == incarnation {
			named = append(named, call.Method)
		}
	}
	return named
}

type taskRetryAnswer struct {
	status int
	body   []byte
}

func (r *taskRetryRig) retryInFlight() <-chan taskRetryAnswer {
	answered := make(chan taskRetryAnswer, 1)
	go func() {
		status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.token)+"/retry", nil, true)
		answered <- taskRetryAnswer{status: status, body: body}
	}()
	return answered
}

func (r *taskRetryRig) answer(what string, answered <-chan taskRetryAnswer) taskRetryAnswer {
	r.t.Helper()
	select {
	case got := <-answered:
		return got
	case <-time.After(taskRetryStart):
		r.t.Fatalf("%s: the operator's retry of %s answered nothing in %s. %s", what, r.token, taskRetryStart, r.say("while it waits"))
	}
	return taskRetryAnswer{}
}

func (r *taskRetryRig) outboxIssued() int64 {
	r.t.Helper()
	var issued int64
	if err := r.pool.QueryRow(r.ctx, `select coalesce(pg_sequence_last_value(pg_get_serial_sequence('outbox', 'id')::regclass), 0)`).Scan(&issued); err != nil {
		r.t.Fatalf("read the outbox's last row id: %v", err)
	}
	return issued
}

func (r *taskRetryRig) quietStop() supervise.Claim {
	r.t.Helper()
	for range 5 {
		stopped := r.stop("the operator stops the stopped worker again")
		issued := r.outboxIssued()
		if stopped.StoppedStartRow == issued &&
			!testwait.Holds(taskRetryHold, testwait.Poll, func() bool { return r.outboxIssued() != issued }) {
			return stopped
		}
	}
	r.t.Fatalf("the premise does not stand: after five stops the outbox still hands out ids past the stop mark. %s", r.say("after the stops"))
	return supervise.Claim{}
}

func (r *taskRetryRig) lockLaunch(launch claim.TaskLaunch) (int, func()) {
	r.t.Helper()
	tx, err := r.pool.BeginTx(r.ctx, pgx.TxOptions{})
	if err != nil {
		r.t.Fatalf("begin the transaction that holds launch %d of %s: %v", launch.Launch, launch.Issue, err)
	}
	var once sync.Once
	release := func() { once.Do(func() { _ = tx.Rollback(context.Background()) }) }
	r.t.Cleanup(release)
	var holder, locked int
	if err := tx.QueryRow(r.ctx, `select pg_backend_pid()`).Scan(&holder); err != nil {
		r.t.Fatalf("read the backend that holds launch %d of %s: %v", launch.Launch, launch.Issue, err)
	}
	if err := tx.QueryRow(r.ctx, `select count(*) from (select 1 from task_agent_launches
		where claim_token = $1 and issue = $2 and task_key = $3 and attempt = $4::uuid and launch = $5 for update) held`,
		string(r.token), launch.Issue, launch.Task, launch.Attempt, int64(launch.Launch)).Scan(&locked); err != nil || locked != 1 {
		r.t.Fatalf("lock launch %d of %s: %d rows locked, %v", launch.Launch, launch.Issue, locked, err)
	}
	return holder, release
}

func (r *taskRetryRig) waitsOn(holder int, statement string) bool {
	var waiting bool
	err := r.pool.QueryRow(r.ctx, `select exists (select 1 from pg_stat_activity
		where $1::int = any(pg_blocking_pids(pid)) and query like $2)`, holder, statement+"%").Scan(&waiting)
	return err == nil && waiting
}

func (r *taskRetryRig) endNoLaunch(launch claim.TaskLaunch) func() {
	r.t.Helper()
	for _, statement := range []string{
		`create function task_retry_ends_no_launch() returns trigger language plpgsql as $$ begin return null; end $$`,
		fmt.Sprintf(`create trigger task_retry_ends_no_launch before update on task_agent_launches for each row
			when (old.claim_token = '%s' and old.launch = %d) execute function task_retry_ends_no_launch()`, r.token, launch.Launch),
	} {
		if _, err := r.pool.Exec(r.ctx, statement); err != nil {
			r.t.Fatalf("make the store update no row of launch %d of %s: %v", launch.Launch, r.token, err)
		}
	}
	return func() {
		r.t.Helper()
		for _, statement := range []string{
			`drop trigger task_retry_ends_no_launch on task_agent_launches`,
			`drop function task_retry_ends_no_launch()`,
		} {
			if _, err := r.pool.Exec(r.ctx, statement); err != nil {
				r.t.Fatalf("let the store update launch %d of %s again: %v", launch.Launch, r.token, err)
			}
		}
	}
}

func (r *taskRetryRig) rowSaid(id int64) []string {
	var said []string
	for line := range strings.Lines(r.logs.String()) {
		entry := map[string]any{}
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		if row, ok := entry["row"].(float64); ok && int64(row) == id {
			said = append(said, fmt.Sprintf("%v (%v)", entry["msg"], entry["error"]))
		}
	}
	return said
}

func (r *taskRetryRig) stopHeld(what string) {
	r.t.Helper()
	if brought := testwait.Holds(taskRetryHold, testwait.Poll, func() bool {
		return r.latest().Launch > r.took.Launch || r.launches() != r.spawned || !r.claim(r.token).StopHolds()
	}); brought {
		r.t.Fatalf("%s brought the worker back. %s; want no launch past %d, no runtime launch and the stop holding",
			what, r.say("after "+what), r.took.Launch)
	}
}

func TestAnOperatorRetryOfAStoppedTaskWorkerStartsItsNextLaunch(t *testing.T) {
	t.Parallel()

	t.Run("an explicit stop holds until a newly authorized retry", func(t *testing.T) {
		t.Parallel()
		r := newTaskRetryRig(t)
		older := r.queueStart()
		stopped := r.stop("the operator's stop ends its session and keeps its task")
		if stopped.StoppedStartRow < older || stopped.Pending == nil || stopped.Pending.ID != r.binding {
			t.Fatalf("the premise does not stand. %s; want the stop mark at row %d or past it and the delivery %s kept",
				r.say("after the stop"), older, r.binding)
		}
		mark := r.mark()
		r.rows.release(older)
		refusedRow := func() int {
			count := 0
			for _, line := range r.linesAfter(mark, taskRetryStopHeld) {
				if row, ok := line["row"].(float64); ok && int64(row) == older && line["claim"] == string(r.token) {
					count++
				}
			}
			return count
		}
		refused := testwait.Holds(taskRetryStart, testwait.Poll, func() bool { return refusedRow() != 0 && r.rowRan(older) })
		after := r.claim(r.token)
		if !refused || r.launches() != r.spawned || r.latest().Launch != r.took.Launch || after.State != supervise.StateQueued ||
			!after.StopHolds() || after.Locator != nil || after.Pending == nil || after.Pending.ID != r.binding {
			t.Fatalf("the retry row %d queued before the stop was not refused by the stop: the daemon logged that refusal %d times. %s; "+
				"want the row refused, no runtime launch and the worker left queued with its stop holding and its delivery %s",
				older, refusedRow(), r.say("after the older retry ran"), r.binding)
		}

		releaseRead := r.holdTaskReconcile()
		r.retry("the retry before the second stop")
		retried := r.claim(r.token)
		if retried.StopHolds() || retried.LastStartRow <= stopped.StoppedStartRow {
			t.Fatalf("the retry did not lift the first stop at row %d. %s", stopped.StoppedStartRow, r.say("after the retry"))
		}
		second := r.stop("the second stop marks the worker stopped again")
		if second.StoppedStartRow < retried.LastStartRow {
			t.Fatalf("the second stop at row %d did not cover the retry at row %d. %s",
				second.StoppedStartRow, retried.LastStartRow, r.say("after the second stop"))
		}
		releaseRead()
		waitForReconcile := r.cueTaskReconcile(pauseTaskWorkRevision)
		waitForReconcile()
		if brought := testwait.Holds(taskRetryHold, testwait.Poll, func() bool {
			return r.latest().Launch > r.took.Launch || r.launches() != r.spawned || !r.claim(r.token).StopHolds()
		}); brought {
			t.Fatalf("the read queued before the second stop (mark %d) brought the worker back. %s; want no launch past %d, no runtime launch "+
				"and the stop holding", second.StoppedStartRow, r.say("after the second stop's read"), r.took.Launch)
		}
		if r.first().EndedAt == nil {
			t.Fatalf("the retry of %s did not record the end of launch %d, which the operator's stop ended. %s",
				r.token, r.took.Launch, r.say("after the retry"))
		}

		r.retry("the retry after the second stop")
		r.awaitNext("the retry after the second stop")
	})

	t.Run("a replayed retry adds no second launch", func(t *testing.T) {
		t.Parallel()
		r := newTaskRetryRig(t)
		r.stop("the operator's stop ends its session and keeps its task")
		heldBind, releaseBind := r.front.hold(taskRetryLaunchBind(r.took.Launch + 1))
		r.retry("the first retry")
		testwait.Receive(t, fmt.Sprintf("the reconcile of %s to bind launch %d after the retry", r.issue, r.took.Launch+1), heldBind)
		between := r.claim(r.token)
		r.retry("the retry replayed between the bindings")
		if between.Pending != nil && between.Pending.TaskLaunch != nil {
			t.Fatalf("the replay did not land between the bindings: the worker still held the delivery %+v. %s",
				between.Pending, r.say("at the replay"))
		}
		releaseBind()
		next, successor := r.awaitNext("the retry and its replay")
		replayed, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.token)+"/retry", nil, true)
		if changed := testwait.Holds(taskRetryHold, testwait.Poll, func() bool { return !r.keeps(next, successor) }); changed {
			t.Fatalf("a retry replayed after launch %d bound (%d, %s) changed the worker. %s; want one runtime launch, no launch past %d, "+
				"and the process, generation %d and delivery %s of launch %d kept", next.Launch, replayed, body,
				r.say("after the replays"), next.Launch, successor.Generation, next.BindingID, next.Launch)
		}
	})

	t.Run("a stale request stops no successor", func(t *testing.T) {
		t.Parallel()
		r := newTaskRetryRig(t)
		gap, stale := r.queueStart(), r.queueStart()
		r.stop("the operator's stop ends its session and keeps its task")
		heldBind, releaseBind := r.front.hold(taskRetryLaunchBind(r.took.Launch + 1))
		r.retry("the retry")
		testwait.Receive(t, fmt.Sprintf("the reconcile of %s to bind launch %d after the retry", r.issue, r.took.Launch+1), heldBind)
		r.rows.release(gap)
		if !testwait.Holds(taskRetryStart, testwait.Poll, func() bool { return r.rowRan(gap) }) {
			t.Fatalf("the start row %d queued before the stop did not run once released between the bindings. %s", gap, r.say("after its release"))
		}
		if brought := testwait.Holds(taskRetryHold, testwait.Poll, func() bool {
			return r.launches() != r.spawned || r.claim(r.token).Locator != nil
		}); brought {
			t.Fatalf("the start row %d queued before the stop, run between the bindings, brought the worker back outside its task: %d runtime launches. %s; "+
				"want no process until launch %d binds", gap, r.launches()-r.spawned, r.say("after the older row ran"), r.took.Launch+1)
		}
		releaseBind()
		next, successor := r.awaitNext("the retry")
		r.rows.release(stale)
		if !testwait.Holds(taskRetryStart, testwait.Poll, func() bool { return r.rowRan(stale) }) {
			t.Fatalf("the start row %d queued before the stop did not run once released. %s", stale, r.say("after its release"))
		}
		if lost := testwait.Holds(taskRetryHold, testwait.Poll, func() bool { return !r.keeps(next, successor) }); lost {
			t.Fatalf("the start row %d left over from launch %d took the next launch away: the runtime was asked %v against the process of launch %d. %s; "+
				"want launch %d left with its process, its generation %d, its delivery %s and one runtime launch",
				stale, r.took.Launch, taskRetryStopsOf(r, successor.Locator.Incarnation), next.Launch, r.say("after the stale start ran"),
				next.Launch, successor.Generation, next.BindingID)
		}
	})

	t.Run("the retry answers 202 and a physical restart follows", func(t *testing.T) {
		t.Parallel()
		r := newTaskRetryRig(t)
		r.stop("the operator's stop ends its session and keeps its task")
		r.retry("the retry")
		r.awaitNext("the retry")
	})

	t.Run("a stop that lands between the retry's read and its check holds", func(t *testing.T) {
		t.Parallel()
		r := newTaskRetryRig(t)
		r.stop("the operator's stop ends its session and keeps its task")
		read := r.quietStop()
		holder, release := r.lockLaunch(r.took)
		answered := r.retryInFlight()
		if !testwait.Holds(taskRetryStart, testwait.Poll, func() bool {
			return len(answered) > 0 || r.waitsOn(holder, "update task_agent_launches")
		}) || len(answered) > 0 {
			release()
			got := r.answer("the retry before the second stop", answered)
			t.Fatalf("the retry of %s did not wait on its end of launch %d, which the test holds: it answered %d (%s). %s",
				r.token, r.took.Launch, got.status, got.body, r.say("after the retry"))
		}
		second := r.stop("the second stop lands while the retry waits between its read of the claim and its check of it")
		release()
		got := r.answer("the retry before the second stop", answered)
		if got.status != http.StatusConflict {
			t.Fatalf("the retry that read the stop of mark %d answered %d (%s) after a second stop (mark %d) landed between its read and its check. %s; "+
				"want 409 and the second stop holding: a retry lifts only the stop it read", read.StoppedStartRow, got.status, got.body,
				second.StoppedStartRow, r.say("after the retry"))
		}
		r.stopHeld("the retry refused by the second stop")
		r.retry("the retry after the second stop")
		r.awaitNext("the retry after the second stop")
	})

	t.Run("a retry whose end of the launch updates no row is refused", func(t *testing.T) {
		t.Parallel()
		r := newTaskRetryRig(t)
		r.stop("the operator's stop ends its session and keeps its task")
		updates := r.endNoLaunch(r.took)
		status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.token)+"/retry", nil, true)
		updates()
		if status != http.StatusConflict {
			t.Fatalf("the retry whose end of launch %d updated no row answered %d (%s). %s; want 409 and the stop holding: "+
				"a retry that ends no launch gives no task back", r.took.Launch, status, body, r.say("after the retry"))
		}
		r.stopHeld("the retry that ended no launch")
		r.retry("the retry once the store ends the launch")
		r.awaitNext("the retry once the store ends the launch")
	})

	t.Run("a stale phase start of another agent ends no successor", func(t *testing.T) {
		t.Parallel()
		const held, other = "key:implementer", "key:stale"
		r := newTaskRetryRigOf(t, func(c *supervise.Claim) { c.SessionAgent = held })
		stale := r.queueStartOf(record.SuperviseRequest{Op: "start", Tree: r.issue, Role: claim.RoleImplementer, Claim: r.token,
			Generation: 1, Phase: phase.Implementing, Agent: other})
		r.stop("the operator's stop ends its session and keeps its task")
		r.retry("the retry")
		next, successor := r.awaitNext("the retry")
		if successor.SessionAgent != held {
			t.Fatalf("the premise does not stand: the next launch runs the session of agent %q. %s; want %q, which the stale row's agent %q is not",
				successor.SessionAgent, r.say("after the retry"), held, other)
		}
		r.rows.release(stale)
		if !testwait.Holds(taskRetryStart, testwait.Poll, func() bool { return r.rowRan(stale) }) {
			t.Fatalf("the phase start row %d queued before the stop did not run once released. %s", stale, r.say("after its release"))
		}
		if lost := testwait.Holds(taskRetryHold, testwait.Poll, func() bool { return !r.keeps(next, successor) }); lost {
			t.Fatalf("the phase start row %d of agent %s, queued before the stop, took launch %d away from its %s worker of agent %s: "+
				"the runtime was asked %v against its process, and the row said %q. %s; want launch %d left with its process, its generation %d, "+
				"its delivery %s and one runtime launch", stale, other, next.Launch, successor.State, held,
				taskRetryStopsOf(r, successor.Locator.Incarnation), r.rowSaid(stale), r.say("after the stale start ran"),
				next.Launch, successor.Generation, next.BindingID)
		}
		t.Logf("the phase start row %d queued before the stop, against the %s next launch %d, said %q", stale, successor.State, next.Launch, r.rowSaid(stale))
	})

	t.Run("a phase start of another agent queued between the stop and the retry ends no successor", func(t *testing.T) {
		t.Parallel()
		const held, other = "key:implementer", "key:stale"
		r := newTaskRetryRigOf(t, func(c *supervise.Claim) { c.SessionAgent = held })
		stopped := r.stop("the operator's stop ends its session and keeps its task")
		between := r.queueStartOf(record.SuperviseRequest{Op: "start", Tree: r.issue, Role: claim.RoleImplementer, Claim: r.token,
			Generation: 1, Phase: phase.Implementing, Agent: other})
		if between <= stopped.StoppedStartRow {
			t.Fatalf("the premise does not stand: the start row %d of agent %s is at or before the stop mark %d, so the stop refuses it. %s",
				between, other, stopped.StoppedStartRow, r.say("after the stop"))
		}
		r.retry("the retry")
		next, successor := r.awaitNext("the retry")
		if successor.SessionAgent != held {
			t.Fatalf("the premise does not stand: the next launch runs the session of agent %q. %s; want %q, which the queued row's agent %q is not",
				successor.SessionAgent, r.say("after the retry"), held, other)
		}
		r.rows.release(between)
		if !testwait.Holds(taskRetryStart, testwait.Poll, func() bool { return r.rowRan(between) }) {
			t.Fatalf("the phase start row %d queued after the stop did not run once released. %s", between, r.say("after its release"))
		}
		if lost := testwait.Holds(taskRetryHold, testwait.Poll, func() bool { return !r.keeps(next, successor) }); lost {
			t.Fatalf("the phase start row %d of agent %s, queued after the stop mark %d and before the retry, took launch %d away from its %s worker "+
				"of agent %s: the runtime was asked %v against its process, and the row said %q. %s; want launch %d left with its process, "+
				"its generation %d, its delivery %s and one runtime launch", between, other, stopped.StoppedStartRow, next.Launch, successor.State,
				held, taskRetryStopsOf(r, successor.Locator.Incarnation), r.rowSaid(between), r.say("after the queued start ran"),
				next.Launch, successor.Generation, next.BindingID)
		}
		t.Logf("the phase start row %d queued after the stop mark %d, against the %s next launch %d, said %q",
			between, stopped.StoppedStartRow, successor.State, next.Launch, r.rowSaid(between))
	})

	t.Run("a phase start of another agent that passed the stop fence before the stop ends no successor", func(t *testing.T) {
		t.Parallel()
		const held, other = "key:implementer", "key:stale"
		r := newTaskRetryRigOf(t, func(c *supervise.Claim) { c.SessionAgent = held })
		early := r.queueStartOf(record.SuperviseRequest{Op: "start", Tree: r.issue, Role: claim.RoleImplementer, Claim: r.token,
			Generation: 1, Phase: phase.Implementing, Agent: other})
		passed, open := r.rows.gate(t, taskRetryAtStopFence, early)
		r.rows.release(early)
		select {
		case <-passed:
		case <-time.After(taskRetryStart):
			t.Fatalf("the premise does not stand: the phase start row %d of agent %s did not pass its claim's stop fence in %s. %s; "+
				"want it to pass while no stop stands, and to wait there", early, other, taskRetryStart, r.say("after its release"))
		}
		stopped := r.stop("the operator's stop ends its session and keeps its task")
		if early >= stopped.StoppedStartRow {
			t.Fatalf("the premise does not stand: the start row %d of agent %s is at or after the stop mark %d, so it is not a row from before the stop. %s",
				early, other, stopped.StoppedStartRow, r.say("after the stop"))
		}
		r.retry("the retry")
		next, successor := r.awaitNext("the retry")
		if successor.SessionAgent != held {
			t.Fatalf("the premise does not stand: the next launch runs the session of agent %q. %s; want %q, which the waiting row's agent %q is not",
				successor.SessionAgent, r.say("after the retry"), held, other)
		}
		open()
		if !testwait.Holds(taskRetryStart, testwait.Poll, func() bool { return r.rowRan(early) }) {
			t.Fatalf("the phase start row %d that passed the stop fence did not run on once let through. %s", early, r.say("after its gate opened"))
		}
		if lost := testwait.Holds(taskRetryHold, testwait.Poll, func() bool { return !r.keeps(next, successor) }); lost {
			t.Fatalf("the phase start row %d of agent %s, which passed its claim's stop fence before the stop mark %d, took launch %d away from its %s worker "+
				"of agent %s once the retry had started it: the runtime was asked %v against its process, and the row said %q. %s; want launch %d left "+
				"with its process, its generation %d, its delivery %s and one runtime launch", early, other, stopped.StoppedStartRow, next.Launch,
				successor.State, held, taskRetryStopsOf(r, successor.Locator.Incarnation), r.rowSaid(early), r.say("after the waiting start ran"),
				next.Launch, successor.Generation, next.BindingID)
		}
		t.Logf("the phase start row %d that passed the stop fence before the stop mark %d, against the %s next launch %d, said %q",
			early, stopped.StoppedStartRow, successor.State, next.Launch, r.rowSaid(early))
	})

	t.Run("a phase start of another agent run between the bindings of the next launch takes no session from its worker", func(t *testing.T) {
		t.Parallel()
		const held, other = "key:implementer", "key:stale"
		r := newTaskRetryRigOf(t, func(c *supervise.Claim) { c.SessionAgent = held })
		stopped := r.stop("the operator's stop ends its session and keeps its task")
		between := r.queueStartOf(record.SuperviseRequest{Op: "start", Tree: r.issue, Role: claim.RoleImplementer, Claim: r.token,
			Generation: 1, Phase: phase.Implementing, Agent: other})
		heldBind, releaseBind := r.front.hold(taskRetryLaunchBind(r.took.Launch + 1))
		r.retry("the retry")
		testwait.Receive(t, fmt.Sprintf("the reconcile of %s to bind launch %d after the retry", r.issue, r.took.Launch+1), heldBind)
		waiting := r.claim(r.token)
		if waiting.Pending != nil && waiting.Pending.TaskLaunch != nil {
			t.Fatalf("the premise does not stand: the worker already holds the delivery %+v between the bindings, so no delivery-free window is under test. %s",
				waiting.Pending, r.say("between the bindings"))
		}
		if !waiting.RunsNothing() {
			t.Fatalf("the premise does not stand: the worker stands %s between the bindings, so it is not the window this case is about. %s",
				waiting.State, r.say("between the bindings"))
		}
		if between >= waiting.LastStartRow {
			t.Fatalf("the premise does not stand: the start row %d is at or past the claim's newest start row %d, so the custody read this case stands on "+
				"is skipped (startclaim.go). %s", between, waiting.LastStartRow, r.say("between the bindings"))
		}
		custody, err := r.st.HasTaskClaim(r.ctx, r.token)
		if err != nil {
			t.Fatalf("read the task custody of %s between the bindings: %v", r.token, err)
		}
		if !custody {
			t.Fatalf("the premise does not stand: the store holds no task launch of %s between the bindings, so the custody read answers no and guards nothing. %s",
				r.token, r.say("between the bindings"))
		}
		r.rows.release(between)
		if !testwait.Holds(taskRetryStart, testwait.Poll, func() bool { return r.rowRan(between) }) {
			t.Fatalf("the phase start row %d of agent %s did not run between the bindings once released. %s", between, other, r.say("after its release"))
		}
		said := r.rowSaid(between)
		if ran := r.claim(r.token); ran.Session != waiting.Session || ran.SessionAgent != held || ran.Generation != waiting.Generation {
			t.Fatalf("the phase start row %d of agent %s, run between the bindings while the stop mark %d had lifted, took the session of its worker: "+
				"it stands in session %q of agent %q at generation %d, and the row said %q. %s; want session %q of agent %q at generation %d kept for "+
				"launch %d", between, other, stopped.StoppedStartRow, ran.Session, ran.SessionAgent, ran.Generation, said,
				r.say("after the queued start ran"), waiting.Session, held, waiting.Generation, r.took.Launch+1)
		}
		if len(said) == 0 {
			t.Fatalf("the daemon said nothing of the phase start row %d, so this case reads no evidence of what the row did. %s",
				between, r.say("after the queued start ran"))
		}
		releaseBind()
		next, successor := r.awaitNext("the retry")
		if lost := testwait.Holds(taskRetryHold, testwait.Poll, func() bool { return !r.keeps(next, successor) }); lost {
			t.Fatalf("the phase start row %d of agent %s, run between the bindings of launch %d while the stop mark %d had lifted, took that launch away "+
				"from its %s worker of agent %s: the runtime was asked %v against its process, and the row said %q. %s; want launch %d started and left "+
				"with its process, its generation %d, its delivery %s and one runtime launch", between, other, next.Launch, stopped.StoppedStartRow,
				successor.State, held, taskRetryStopsOf(r, successor.Locator.Incarnation), said, r.say("after the queued start ran"),
				next.Launch, successor.Generation, next.BindingID)
		}
		if successor.SessionAgent != held {
			t.Fatalf("launch %d runs the session of agent %q after the phase start row %d ran between the bindings. %s; want the session of agent %q",
				next.Launch, successor.SessionAgent, between, r.say("after the retry"), held)
		}
		t.Logf("the phase start row %d run between the bindings of launch %d, against the %s worker, said %q",
			between, next.Launch, successor.State, said)
	})

	t.Run("a phase start of another agent that read its stopped claim before the retry starts no session after it", func(t *testing.T) {
		t.Parallel()
		const held, other = "key:implementer", "key:stale"
		r := newTaskRetryRigOf(t, func(c *supervise.Claim) { c.SessionAgent = held })
		early := r.queueStartOf(record.SuperviseRequest{Op: "start", Tree: r.issue, Role: claim.RoleImplementer, Claim: r.token,
			Generation: 1, Phase: phase.Implementing, Agent: other})
		passed, openFence := r.rows.gate(t, taskRetryAtStopFence, early)
		recording, openRecord := r.rows.gate(t, taskRetryAtStartRecord, early)
		r.rows.release(early)
		testwait.Receive(t, fmt.Sprintf("the phase start row %d of agent %s at its claim's stop fence before the stop", early, other), passed)
		stopped := r.stop("the operator's stop ends its session and keeps its task")
		openFence()
		select {
		case <-recording:
		case <-time.After(taskRetryStart):
			t.Fatalf("the premise does not stand: the phase start row %d of agent %s, let on after the stop mark %d, did not reach the record of its start in %s. %s; "+
				"want it to read its stopped claim and go on", early, other, stopped.StoppedStartRow, taskRetryStart, r.say("after the stop"))
		}
		releaseRead := r.holdTaskReconcile()
		r.retryPastRow(early)
		if waiting := r.claim(r.token); waiting.State != supervise.StateQueued || waiting.StopHolds() || waiting.LastStartRow <= early {
			t.Fatalf("the premise does not stand: the retry did not leave the worker queued with its stop lifted past row %d. %s",
				early, r.say("after the retry"))
		}
		openRecord()
		if !testwait.Holds(taskRetryStart, testwait.Poll, func() bool { return r.rowRan(early) }) {
			t.Fatalf("the phase start row %d of agent %s did not run on once let through. %s", early, other, r.say("after its gate opened"))
		}
		if brought := testwait.Holds(taskRetryHold, testwait.Poll, func() bool {
			return r.launches() != r.spawned || r.claim(r.token).Locator != nil
		}); brought {
			t.Fatalf("the phase start row %d of agent %s, which read its claim before the retry and recorded its start after it, started the worker "+
				"outside its task: %d runtime launches, and the row said %q. %s; want no process until the reconcile starts launch %d",
				early, other, r.launches()-r.spawned, r.rowSaid(early), r.say("after the row ran"), r.took.Launch+1)
		}
		releaseRead()
		next, successor := r.awaitNext("the retry")
		if successor.SessionAgent != held {
			t.Fatalf("the next launch runs the session of agent %q. %s; want %q, which the row's agent %q is not",
				successor.SessionAgent, r.say("after the retry"), held, other)
		}
		if lost := testwait.Holds(taskRetryHold, testwait.Poll, func() bool { return !r.keeps(next, successor) }); lost {
			t.Fatalf("launch %d did not keep its %s worker after the phase start row %d ran: the runtime was asked %v against its process. %s; "+
				"want its process, its generation %d, its delivery %s and one runtime launch", next.Launch, successor.State, early,
				taskRetryStopsOf(r, successor.Locator.Incarnation), r.say("after the row ran"), successor.Generation, next.BindingID)
		}
		t.Logf("the phase start row %d that read its claim before the retry, against the stop mark %d, said %q",
			early, stopped.StoppedStartRow, r.rowSaid(early))
	})

	t.Run("a phase start of another agent queued after the stop that read its claim before the retry starts no session of its own after it", func(t *testing.T) {
		t.Parallel()
		const held, other = "key:implementer", "key:stale"
		r := newTaskRetryRigOf(t, func(c *supervise.Claim) { c.SessionAgent = held })
		stopped := r.stop("the operator's stop ends its session and keeps its task")
		late := r.queueStartOf(record.SuperviseRequest{Op: "start", Tree: r.issue, Role: claim.RoleImplementer, Claim: r.token,
			Generation: 1, Phase: phase.Implementing, Agent: other})
		if late <= stopped.StoppedStartRow {
			t.Fatalf("the premise does not stand: the start row %d of agent %s is at or before the stop mark %d, so the stop refuses it. %s",
				late, other, stopped.StoppedStartRow, r.say("after the stop"))
		}
		recording, openRecord := r.rows.gate(t, taskRetryAtStartRecord, late)
		r.rows.release(late)
		select {
		case <-recording:
		case <-time.After(taskRetryStart):
			t.Fatalf("the premise does not stand: the phase start row %d of agent %s, queued after the stop mark %d, did not reach the record of its start "+
				"in %s. %s; want it to read its stopped claim before the retry and go on", late, other, stopped.StoppedStartRow, taskRetryStart,
				r.say("after its release"))
		}
		heldBind, releaseBind := r.front.hold(taskRetryLaunchBind(r.took.Launch + 1))
		r.retryPastRow(late)
		testwait.Receive(t, fmt.Sprintf("the reconcile of %s to bind launch %d after the retry", r.issue, r.took.Launch+1), heldBind)
		waiting := r.claim(r.token)
		if waiting.State != supervise.StateQueued || waiting.StopHolds() || late >= waiting.LastStartRow {
			t.Fatalf("the premise does not stand: the retry did not leave the worker queued with its stop lifted at a start newer than row %d. %s",
				late, r.say("after the retry"))
		}
		if waiting.Pending != nil && waiting.Pending.TaskLaunch != nil {
			t.Fatalf("the premise does not stand: the worker already holds the delivery %+v after the retry, so no delivery-free window is under test. %s",
				waiting.Pending, r.say("after the retry"))
		}
		openRecord()
		if !testwait.Holds(taskRetryStart, testwait.Poll, func() bool { return r.rowRan(late) }) {
			t.Fatalf("the phase start row %d of agent %s did not run on once let through. %s", late, other, r.say("after its gate opened"))
		}
		said := r.rowSaid(late)
		if ran := r.claim(r.token); ran.Session != waiting.Session || ran.SessionAgent != held || ran.Generation != waiting.Generation ||
			r.launches() != r.spawned || ran.Locator != nil {
			t.Fatalf("the phase start row %d of agent %s, which read its claim before the retry and recorded its start after it, started the worker "+
				"outside its task: it stands in session %q of agent %q at generation %d after %d runtime launches, and the row said %q. %s; "+
				"want session %q of agent %q at generation %d and no process until the reconcile starts launch %d", late, other, ran.Session,
				ran.SessionAgent, ran.Generation, r.launches()-r.spawned, said, r.say("after the row ran"), waiting.Session, held,
				waiting.Generation, r.took.Launch+1)
		}
		if len(said) == 0 {
			t.Fatalf("the daemon said nothing of the phase start row %d, so this case reads no evidence of what the row did. %s",
				late, r.say("after the row ran"))
		}
		releaseBind()
		next, successor := r.awaitNext("the retry")
		if lost := testwait.Holds(taskRetryHold, testwait.Poll, func() bool { return !r.keeps(next, successor) }); lost {
			t.Fatalf("launch %d did not keep its %s worker after the phase start row %d ran: the runtime was asked %v against its process. %s; "+
				"want its process, its generation %d, its delivery %s and one runtime launch", next.Launch, successor.State, late,
				taskRetryStopsOf(r, successor.Locator.Incarnation), r.say("after the row ran"), successor.Generation, next.BindingID)
		}
		if successor.SessionAgent != held {
			t.Fatalf("launch %d runs the session of agent %q after the phase start row %d ran. %s; want the session of agent %q",
				next.Launch, successor.SessionAgent, late, r.say("after the retry"), held)
		}
		t.Logf("the phase start row %d queued after the stop mark %d that read its claim before the retry said %q",
			late, stopped.StoppedStartRow, said)
	})

	t.Run("a phase start of another agent that passed the end fence before the retry cuts short no start of the next launch", func(t *testing.T) {
		t.Parallel()
		const held, other = "key:implementer", "key:stale"
		r := newTaskRetryRigOf(t, func(c *supervise.Claim) { c.SessionAgent = held })
		early := r.queueStartOf(record.SuperviseRequest{Op: "start", Tree: r.issue, Role: claim.RoleImplementer, Claim: r.token,
			Generation: 1, Phase: phase.Implementing, Agent: other})
		cutting, openCut := r.rows.gate(t, taskRetryAtStartCut, 0)
		r.rows.release(early)
		select {
		case <-cutting:
		case <-time.After(taskRetryStart):
			t.Fatalf("the premise does not stand: the phase start row %d of agent %s did not ask its running claim to end in %s. %s; "+
				"want it to pass the end fence while no stop stands, and to wait before it cuts any start short", early, other, taskRetryStart, r.say("after its release"))
		}
		stopped := r.stop("the operator's stop ends its session and keeps its task")
		starting, openStart := r.rows.gate(t, taskRetryAtProcessStart, 0)
		r.retryPastRow(early)
		select {
		case <-starting:
		case <-time.After(taskRetryStart):
			t.Fatalf("the premise does not stand: the retry's reconcile did not begin the start of launch %d in %s. %s",
				r.took.Launch+1, taskRetryStart, r.say("after the retry"))
		}
		mark := r.mark()
		openCut()
		if cut := testwait.Holds(taskRetryHold, testwait.Poll, func() bool { return len(r.linesAfter(mark, taskRetryStartCut)) != 0 }); cut {
			t.Fatalf("the phase start row %d of agent %s, which passed its claim's end fence before the stop mark %d and the retry, cut short the start "+
				"of launch %d in flight: the daemon logged %q. %s; want the start of launch %d left to finish",
				early, other, stopped.StoppedStartRow, r.took.Launch+1, taskRetryStartCut, r.say("after the row's end went on"), r.took.Launch+1)
		}
		openStart()
		if !testwait.Holds(taskRetryStart, testwait.Poll, func() bool { return r.rowRan(early) }) {
			t.Fatalf("the phase start row %d of agent %s did not run on once let through. %s", early, other, r.say("after the start went on"))
		}
		next, successor := r.awaitNext("the retry")
		if successor.SessionAgent != held {
			t.Fatalf("the next launch runs the session of agent %q. %s; want %q, which the row's agent %q is not",
				successor.SessionAgent, r.say("after the retry"), held, other)
		}
		if lost := testwait.Holds(taskRetryHold, testwait.Poll, func() bool { return !r.keeps(next, successor) }); lost {
			t.Fatalf("launch %d did not keep its %s worker after the phase start row %d ran: the runtime was asked %v against its process. %s; "+
				"want its process, its generation %d, its delivery %s and one runtime launch", next.Launch, successor.State, early,
				taskRetryStopsOf(r, successor.Locator.Incarnation), r.say("after the row ran"), successor.Generation, next.BindingID)
		}
		t.Logf("the phase start row %d that passed the end fence before the stop mark %d, against the %s next launch %d, said %q",
			early, stopped.StoppedStartRow, successor.State, next.Launch, r.rowSaid(early))
	})
}

func (r *taskRetryRig) retryInANewSession(what string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.token)+"/retry", map[string]any{"freshSession": true}, true)
	if status/100 != 2 {
		r.t.Fatalf("%s: the operator's retry of %s in a new session = %d; body %s, want it accepted. %s", what, r.token, status, body, r.say("after the retry"))
	}
}

func (r *taskRetryRig) failWhileTheDaemonIsDown() supervise.Claim {
	r.t.Helper()
	return r.failWhileTheDaemonIsDownAs("locator = null", false)
}

func (r *taskRetryRig) failWithItsProcessEnded() supervise.Claim {
	r.t.Helper()
	return r.failWhileTheDaemonIsDownAs(`process_ended_at = now(), process_ended_generation = generation,
		process_ended_incarnation = locator->>'incarnation'`, true)
}

func (r *taskRetryRig) failWhileTheDaemonIsDownAs(process string, keepsLocator bool) supervise.Claim {
	r.t.Helper()
	if loc := r.claim(r.token).Locator; loc != nil {
		if err := r.rt.Runtime.Stop(r.ctx, *loc); err != nil {
			r.t.Fatalf("end the process of %s: %v", r.token, err)
		}
	}
	r.d.stop()
	if _, err := r.pool.Exec(r.ctx, `update claims set state = 'failed', `+process+`, failure = 'the runtime refused its launch',
		failure_cause = 'launch_refused', failed_at = now() where token = $1`, string(r.token)); err != nil {
		r.t.Fatalf("fail %s while the daemon is down: %v", r.token, err)
	}
	rebindHeldPorts(r.t, &r.cfg)
	r.boot()
	failed := r.awaitState(r.token, supervise.StateFailed, "the boot reads the worker failed")
	if brought := testwait.Holds(taskRetryHold, testwait.Poll, func() bool { return r.launches() != r.spawned }); brought ||
		(failed.Locator != nil) != keepsLocator || keepsLocator && failed.ProcessEndedAt().IsZero() {
		r.t.Fatalf("the premise does not stand: the boot brought the failed worker back, or it reads the worker's locator %+v with its "+
			"process end at %s. %s; want it failed with no process, keeping its locator %t", failed.Locator, failed.ProcessEndedAt(),
			r.say("after the boot"), keepsLocator)
	}
	return failed
}

func TestAFreshSessionRetryOfATaskWorkerWhoseProcessEndedStartsItsNextLaunchInANewSession(t *testing.T) {
	t.Parallel()
	r := newTaskRetryRig(t)
	failed := r.failWithItsProcessEnded()
	r.retryInANewSession("the retry in a new session")
	_, successor := r.awaitNext("the retry in a new session")
	if successor.Session == failed.Session {
		t.Fatalf("the retry in a new session started launch %d in the session %s that the failed worker held. %s; want a new session",
			r.took.Launch+1, failed.Session, r.say("after the retry"))
	}
}

func (r *taskRetryRig) failWithItsProcessLiving() supervise.Claim {
	r.t.Helper()
	live := r.claim(r.token).Locator
	if live == nil {
		r.t.Fatalf("the premise does not stand: %s has no process to keep living. %s", r.token, r.say("before the failure"))
	}
	r.d.stop()
	if _, err := r.pool.Exec(r.ctx, `update claims set state = 'failed', failure = 'the runtime refused its launch',
		failure_cause = 'launch_refused', failed_at = now() where token = $1`, string(r.token)); err != nil {
		r.t.Fatalf("fail %s while the daemon is down and its process lives: %v", r.token, err)
	}
	rebindHeldPorts(r.t, &r.cfg)
	r.boot()
	failed := r.awaitState(r.token, supervise.StateFailed, "the boot reads the worker failed while its process lives")
	if brought := testwait.Holds(taskRetryHold, testwait.Poll, func() bool { return r.launches() != r.spawned }); brought ||
		failed.Locator == nil || failed.Locator.Incarnation != live.Incarnation || !failed.ProcessEndedAt().IsZero() ||
		len(taskRetryStopsOf(r, live.Incarnation)) != 0 {
		r.t.Fatalf("the premise does not stand: the boot brought the failed worker back, stopped its process, or reads its locator %+v "+
			"with its process end at %s. %s; want it failed, keeping the locator of its living process %s with no recorded end",
			failed.Locator, failed.ProcessEndedAt(), r.say("after the boot"), live.Incarnation)
	}
	return failed
}

func TestAFreshSessionRetryOfAFailedTaskWorkerWhoseProcessLivesIsRefusedAndKeepsItsSession(t *testing.T) {
	t.Parallel()
	r := newTaskRetryRig(t)
	failed := r.failWithItsProcessLiving()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.token)+"/retry", map[string]any{"freshSession": true}, true)
	if status != http.StatusConflict || !strings.Contains(string(body), "has a process now") {
		t.Fatalf("the operator's retry in a new session of %s, whose process lives, = %d; body %s. %s; want 409 naming the process it has now",
			r.token, status, body, r.say("after the retry"))
	}
	if brought := testwait.Holds(taskRetryHold, testwait.Poll, func() bool {
		return r.launches() != r.spawned || r.latest().Launch != r.took.Launch
	}); brought {
		t.Fatalf("the refused retry in a new session of %s started a process or a next launch. %s; want neither", r.token, r.say("after the refusal"))
	}
	c := r.claim(r.token)
	if c.State != supervise.StateFailed || c.Session != failed.Session || c.Locator == nil || c.Locator.Incarnation != failed.Locator.Incarnation ||
		r.first().EndedAt != nil || len(taskRetryStopsOf(r, failed.Locator.Incarnation)) != 0 {
		t.Fatalf("the refused retry in a new session changed %s. %s; want it failed in its session %s, keeping its living process %s "+
			"and launch %d open", r.token, r.say("after the refusal"), failed.Session, failed.Locator.Incarnation, r.took.Launch)
	}
}

func TestARetriedTaskWorkerThatAsksForItsTaskByCommandIsNotToldItHasNone(t *testing.T) {
	t.Parallel()
	r := newTaskRetryRig(t)
	stopped := r.stop("the operator's stop ends its session and keeps its task")
	r.retry("the retry")
	r.awaitNext("the retry")
	c := r.claim(r.token)
	if c.StopHolds() {
		t.Fatalf("the premise does not stand: the stop of mark %d still holds after the retry. %s", stopped.StoppedStartRow, r.say("after the retry"))
	}
	answer, held := (&taskwayRuns{}).workHeld(r.ctx, func(claim.Token) (supervise.Claim, bool) { return c, true },
		func(context.Context, string) (taskWorkHold, error) { return taskWorkFree, nil }, r.token, r.issue, "ask")
	if held {
		t.Fatalf("the retried worker that asks for its task by command is told %q (%q) while no stop holds it: stop mark %d at last start row %d. %s; "+
			"want its task", answer.State, answer.Reason, c.StoppedStartRow, c.LastStartRow, r.say("after the retry"))
	}
}

func TestAStopTheWorkflowRecordsAfterARetryEndedTheLaunchHoldsAndTheRetryAnswersItsConflict(t *testing.T) {
	t.Parallel()
	r := newTaskRetryRig(t)
	read := r.stop("the operator's stop ends its session and keeps its task")
	tx, err := r.pool.BeginTx(r.ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the workflow's stop of %s: %v", r.token, err)
	}
	var once sync.Once
	rollback := func() { once.Do(func() { _ = tx.Rollback(context.Background()) }) }
	t.Cleanup(rollback)
	var holder int
	if err := tx.QueryRow(r.ctx, `select pg_backend_pid()`).Scan(&holder); err != nil {
		t.Fatalf("read the backend of the workflow's stop of %s: %v", r.token, err)
	}
	var later int64
	var answered <-chan taskRetryAnswer
	if err := store.QueueClaimStop(r.ctx, tx, r.token, func() (int64, error) {
		row, err := r.records.EnqueueID(r.ctx, tx, mustOutboxRow(t, r.issue, record.SuperviseRequest{Op: "end_session", Tree: r.issue,
			Role: claim.RoleImplementer, Claim: r.token, Generation: 1, Reason: "the workflow stops the worker"}, r.clock.Now()))
		if err != nil {
			return 0, err
		}
		later = row
		r.rows.mu.Lock()
		r.rows.held[later] = true
		r.rows.mu.Unlock()
		answered = r.retryInFlight()
		if !testwait.Holds(taskRetryStart, testwait.Poll, func() bool {
			return len(answered) > 0 || r.first().EndedAt != nil && r.waitsOn(holder, "select stopped_start_row from claims")
		}) || len(answered) > 0 {
			rollback()
			got := r.answer("the retry", answered)
			t.Fatalf("the retry of %s answered %d (%s) while the workflow's stop held its outbox row %d and had not yet recorded its mark, or it "+
				"did not end launch %d and wait on the stop's lock of the claim. %s; want the retry to wait for the stop, then answer its conflict",
				r.token, got.status, got.body, later, r.took.Launch, r.say("after the retry"))
		}
		return row, nil
	}); err != nil {
		t.Fatalf("queue the workflow's stop of %s: %v", r.token, err)
	}
	if err := tx.Commit(r.ctx); err != nil {
		t.Fatalf("commit the workflow's stop of %s at row %d: %v", r.token, later, err)
	}
	got := r.answer("the retry", answered)
	stored, found, err := r.st.ReadClaim(r.ctx, r.token)
	if err != nil || !found {
		t.Fatalf("read the claim %s after the retry: %v, found %v", r.token, err, found)
	}
	if got.status != http.StatusConflict || !stored.StopHolds() || stored.StoppedStartRow != later {
		t.Fatalf("the retry that read the stop of mark %d answered %d (%s) after the workflow recorded its stop at row %d between the retry's end of "+
			"launch %d and its start past the stop; the store holds the stop mark %d at last start row %d, holding %v. %s; want 409 and the "+
			"workflow's stop holding: a retry lifts only the stop it read", read.StoppedStartRow, got.status, got.body, later, r.took.Launch,
			stored.StoppedStartRow, stored.LastStartRow, stored.StopHolds(), r.say("after the retry"))
	}
	if brought := testwait.Holds(taskRetryHold, testwait.Poll, func() bool {
		return r.launches() != r.spawned || r.claim(r.token).Locator != nil
	}); brought {
		t.Fatalf("the retry refused by the workflow's stop at row %d brought the worker back. %s; want no runtime launch", later, r.say("after the refusal"))
	}
	r.retry("the retry sent again after the workflow's stop refused the first")
	r.awaitNext("the retry sent again after the workflow's stop refused the first")
}

func TestAFreshSessionRetryOfAStoppedTaskWorkerStartsItsNextLaunchInANewSession(t *testing.T) {
	t.Parallel()
	r := newTaskRetryRig(t)
	stopped := r.stop("the operator's stop ends its session and keeps its task")
	if stopped.Session == "" {
		t.Fatalf("the premise does not stand: the stop left %s no session. %s", r.token, r.say("after the stop"))
	}
	r.retryInANewSession("the retry in a new session")
	_, successor := r.awaitNext("the retry in a new session")
	if successor.Session == stopped.Session {
		t.Fatalf("the retry in a new session started launch %d in the session %s that the stop left. %s; want a new session",
			r.took.Launch+1, stopped.Session, r.say("after the retry"))
	}
}

func TestAFreshSessionRetryOfAFailedTaskWorkerStartsItsNextLaunchInANewSession(t *testing.T) {
	t.Parallel()
	r := newTaskRetryRig(t)
	failed := r.failWhileTheDaemonIsDown()
	if failed.Session == "" {
		t.Fatalf("the premise does not stand: the failed %s holds no session. %s", r.token, r.say("after the boot"))
	}
	r.retryInANewSession("the retry in a new session")
	_, successor := r.awaitNext("the retry in a new session")
	if successor.Session == failed.Session {
		t.Fatalf("the retry in a new session started launch %d in the session %s that the failed worker held. %s; want a new session",
			r.took.Launch+1, failed.Session, r.say("after the retry"))
	}
}

func TestAFreshSessionRetryOfATaskWorkerQueuedForItsNextLaunchStartsThatLaunchInANewSession(t *testing.T) {
	t.Parallel()
	r := newTaskRetryRig(t)
	stopped := r.stop("the operator's stop ends its session and keeps its task")
	releaseRead := r.holdTaskReconcile()
	r.retry("the plain retry")
	waiting := r.claim(r.token)
	if waiting.State != supervise.StateQueued || waiting.StopHolds() || waiting.Locator != nil || waiting.Pending == nil ||
		waiting.Pending.TaskLaunch == nil || waiting.Session == "" || waiting.Session != stopped.Session || r.launches() != r.spawned {
		releaseRead()
		t.Fatalf("the premise does not stand: after the plain retry, while its reconcile waits on the workflow read, %s. %s; "+
			"want it queued for its next launch with no process, its stop lifted, its task held and its session %s kept",
			r.token, r.say("after the plain retry"), stopped.Session)
	}
	r.retryInANewSession("the retry in a new session")
	releaseRead()
	_, successor := r.awaitNext("the retry in a new session")
	if successor.Session == stopped.Session {
		t.Fatalf("the retry in a new session of the worker queued for launch %d started it in the session %s it held. %s; want a new session",
			r.took.Launch+1, stopped.Session, r.say("after the retry"))
	}
}

func TestAPlainRetryOfAFailedTaskWorkerStartsIt(t *testing.T) {
	t.Parallel()
	r := newTaskRetryRig(t)
	r.failWhileTheDaemonIsDown()
	before := r.launches()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.token)+"/retry", nil, true)
	if status/100 != 2 {
		t.Fatalf("the operator's retry of the failed %s = %d; body %s, want it accepted. %s", r.token, status, body, r.say("after the retry"))
	}
	if !testwait.Holds(taskRetryStart, testwait.Poll, func() bool { return r.launches() > before }) {
		t.Fatalf("the operator's retry of the failed %s answered %d (%s) and started nothing in %s. %s; want its worker started again",
			r.token, status, body, taskRetryStart, r.say("after the retry"))
	}
}
