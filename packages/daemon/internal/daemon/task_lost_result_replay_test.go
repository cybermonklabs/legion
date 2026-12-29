package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/sqlcheck"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// A task's worker can report to Dispatch before the result of the prompt that carried the task reaches
// the daemon; that result is what marks the delivery ran (supervise promptResulted, store
// MarkDeliveryRan). These tests hold the result back, with and without a daemon restart between the
// turn and the replay, and require:
//   - every reconcile before the result keeps the delivery row (settleTaskDelivery,
//     task_launch_delivery.go; supervise.Machine.DropSettledTaskDelivery);
//   - a send that goes out again goes out as the same delivery, attempt and launch number, and no
//     second launch is reserved (R52/R53: a repeat is exact or it is not sent);
//   - the daemon asks Dispatch for no new launch confirmation, so every answer it acts on is the stored
//     one, and every snapshot it reads holds the one stored receipt;
//   - the hold ends when the result comes or when the process ends;
//   - at every point, the delivered work is named by the durable launch row and Dispatch's stored
//     receipt alone.
//
// Each point's durable records are logged as RAN_RECORD lines: a survey of every table for rows that
// name the delivery, read from the store.

// lostResultPlantSecondLaunch is the planted control: set true, the replay reserves a second launch of
// the same attempt (as a daemon that took the held delivery for lost work would), and the tests must fail.
const lostResultPlantSecondLaunch = false

// lostResultPlantSameLaunch is the second planted control: set true, the replay calls ReserveTaskLaunch
// for launch 1 again, which reserves no new row (the store returns the existing launch), so only the
// count of ReserveTaskLaunch calls can catch it.
const lostResultPlantSameLaunch = false

// lostResultReserveStatement is the row lock that ReserveTaskLaunch, and no other store call, sends
// (store/task_custody.go ReserveTaskLaunch).
const lostResultReserveStatement = "from task_agent_launches where issue = $1 and attempt = $2::uuid and team_run = $3::uuid order by launch desc limit 1 for update"

// lostResultReserves counts the ReserveTaskLaunch calls on the rig's store and passes every statement on
// to the binary's SQL check.
type lostResultReserves struct {
	*sqlcheck.Tracer
	calls atomic.Int64
}

func (r *lostResultReserves) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, lostResultReserveStatement) {
		r.calls.Add(1)
	}
	return r.Tracer.TraceQueryStart(ctx, conn, data)
}

// lostResultIdentity reads the task report identity the daemon puts at the end of a task's prompt
// (task_launch_brief.go).
type lostResultIdentity struct {
	Run       string `json:"run"`
	Launch    uint64 `json:"launch"`
	BindingID string `json:"binding_id"`
}

func lostResultIdentityOf(t *testing.T, p fake.Prompt) lostResultIdentity {
	t.Helper()
	_, encoded, found := strings.Cut(p.Message, "\n\nTask report identity: ")
	var identity lostResultIdentity
	if err := json.Unmarshal([]byte(encoded), &identity); !found || err != nil {
		t.Fatalf("the prompt of delivery %s carries no task report identity (%t, %v): %q", p.DeliveryID, found, err, p.Message)
	}
	return identity
}

const lostResultReceipt = "5b8f6d0e-2c1a-4f3e-9d7b-1a2b3c4d5e6f"

const lostResultRepository = "acme/widgets"

type lostResultClock struct {
	mu     sync.Mutex
	shift  time.Duration
	timers []*lostResultTimer
}

type lostResultTimer struct {
	clock   *lostResultClock
	due     time.Time
	f       func()
	stopped bool
}

func (t *lostResultTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	was := !t.stopped
	t.stopped = true
	return was
}

func (c *lostResultClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.shift)
}

func (c *lostResultClock) AfterFunc(d time.Duration, f func()) supervise.Cancel {
	return c.At(c.Now().Add(d), f)
}

func (c *lostResultClock) At(due time.Time, f func()) supervise.Cancel {
	c.mu.Lock()
	defer c.mu.Unlock()
	timer := &lostResultTimer{clock: c, due: due, f: f}
	c.timers = append(c.timers, timer)
	return timer
}

func (c *lostResultClock) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

// pass moves the clock on by d, then runs each armed timer that is due, earliest first, including a
// timer that one of them arms. It returns how many ran.
func (c *lostResultClock) pass(t *testing.T, d time.Duration) int {
	t.Helper()
	c.mu.Lock()
	c.shift += d
	c.mu.Unlock()
	for ran := 0; ; ran++ {
		if ran > 64 {
			t.Fatal("the timers kept arming due timers: more than 64 ran in one pass")
		}
		c.mu.Lock()
		now := time.Now().Add(c.shift)
		var next *lostResultTimer
		for _, timer := range c.timers {
			if !timer.stopped && !timer.due.After(now) && (next == nil || timer.due.Before(next.due)) {
				next = timer
			}
		}
		if next != nil {
			next.stopped = true
		}
		c.mu.Unlock()
		if next == nil {
			return ran
		}
		next.f()
	}
}

// lostResultDispatch is Dispatch for these tests: it confirms launch 1 of the one attempt and refuses
// every other launch (taskConfirmationTestClient), and it records every confirmation the daemon asks for.
type lostResultDispatch struct {
	taskConfirmationTestClient
	mu    sync.Mutex
	asked []string
}

func (c *lostResultDispatch) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	c.mu.Lock()
	c.asked = append(c.asked, fmt.Sprintf("%s/%s/%d/%s", issue, attempt, number, binding.BindingID))
	c.mu.Unlock()
	return c.taskConfirmationTestClient.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
}

func (c *lostResultDispatch) confirmationsAsked() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.asked...)
}

type lostResultRig struct {
	t        *testing.T
	ctx      context.Context
	st       *store.Store
	r        *issueRig
	sup      *supervisor
	clock    *lostResultClock
	client   *lostResultDispatch
	w        *workflowRuntime
	worker   claim.Token
	machine  *supervise.Machine
	conn     *fake.Conn
	snapshot dispatch.WorkflowSnapshot
	slot     dispatch.WorkflowTaskSlot
	launch   store.SavedTaskLaunch
	// prompts counts the sends of the task before the current connection, for exactness checks.
	prompts []fake.Prompt
	// reserves counts ReserveTaskLaunch calls on st; restarted is set once the second daemon runs.
	reserves  *lostResultReserves
	restarted bool
}

// newLostResultRig delivers the task of launch 1 to a ready worker and sees the prompt reach it. The first
// daemon runs on first, its clock: a restart test gives it a clock whose timers never run, so nothing the
// stopped daemon armed acts after the restart.
func newLostResultRig(t *testing.T, first supervise.Clock) *lostResultRig {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	reserves := &lostResultReserves{Tracer: sqlcheck.Process}
	counted, err := store.OpenGated(context.Background(), st.Pool().Config().ConnString(), pg.Gate{}, reserves)
	if err != nil {
		t.Fatalf("open the counted store on the test database: %v", err)
	}
	testpg.ForProject(counted.Pool())
	t.Cleanup(counted.Close)
	st = counted
	r := newIssueRig(t)
	clock := &lostResultClock{}
	if first == nil {
		first = clock
	}
	r.sup.store, r.sup.deps.Store, r.sup.deps.Clock = st, st, first
	r.sup.deps.TaskClaim = st.HasTaskClaim
	worker, err := claim.NewToken(r.project, custodyTestIssue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	lifetime, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: worker, Project: r.project, Issue: custodyTestIssue,
		Tree: custodyTestIssue, TreeEpoch: lifetime.Epoch, Role: claim.RoleArchitect, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	r.conns.Register(worker, conn)
	r.rt.ScriptPodRepository(worker, lostResultRepository)
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: worker}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(worker, machine)
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &lostResultDispatch{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}}
	rig := &lostResultRig{t: t, ctx: ctx, st: st, r: r, sup: r.sup, clock: clock, client: client, worker: worker, machine: machine, conn: conn, reserves: reserves,
		snapshot: dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Repository: new(lostResultRepository), Open: true,
			Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun,
				Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "owner", Repository: lostResultRepository}, Current: true}}},
		slot: dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}}
	rig.w = &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	if err := rig.w.launchSelectedTask(ctx, rig.snapshot, rig.slot); err != nil {
		t.Fatal(err)
	}
	testwait.Returns(t, "the task's send to end", machine.Wait)
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "build", custodyTestAttempt)
	if err != nil || !found || launch.Launch != 1 || launch.Claim != worker || launch.Session == "" || launch.ProcessGeneration == 0 || launch.ProcessLocator == nil {
		t.Fatalf("premise: launch 1 was not bound to the ready worker: %+v, found %t, %v", launch, found, err)
	}
	rig.launch = launch
	if prompts := conn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != launch.BindingID {
		t.Fatalf("premise: the worker was sent %+v, want the one delivery of binding %s", prompts, launch.BindingID)
	}
	if asked := client.confirmationsAsked(); len(asked) != 1 {
		t.Fatalf("premise: the launch asked Dispatch for %v, want one confirmation", asked)
	}
	if calls := reserves.calls.Load(); calls != 1 {
		t.Fatalf("premise: the launch called ReserveTaskLaunch %d times, want once (the counter does not see the call)", calls)
	}
	if id := lostResultIdentityOf(t, conn.Prompts()[0]); id != (lostResultIdentity{Run: launch.Attempt, Launch: 1, BindingID: launch.BindingID}) {
		t.Fatalf("premise: the first prompt names %+v, want attempt %s launch 1 binding %s", id, launch.Attempt, launch.BindingID)
	}
	rig.read("the task's prompt reached the worker")
	return rig
}

func (rig *lostResultRig) handle(ev supervise.Event) {
	rig.t.Helper()
	if err := rig.machine.Handle(rig.ctx, ev); err != nil {
		rig.t.Fatalf("handle %T: %v", ev, err)
	}
	testwait.Returns(rig.t, fmt.Sprintf("the worker's machine to settle %T", ev), rig.machine.Wait)
}

func (rig *lostResultRig) turnStarts() {
	rig.t.Helper()
	rig.handle(supervise.StreamTurnStart{Claim: rig.worker, DeliveryID: rig.launch.BindingID})
	if p := rig.machine.Claim().Pending; p == nil || p.ID != rig.launch.BindingID || p.ConfirmedAt.IsZero() {
		rig.t.Fatalf("premise: after the turn's start the worker holds %+v, want delivery %s confirmed", p, rig.launch.BindingID)
	}
}

// reportHeld gives the snapshot the worker's report, which Dispatch accepted and stores.
func (rig *lostResultRig) reportHeld() {
	rig.t.Helper()
	rig.snapshot.Attempts[0].Report = &report.Receipt{ID: lostResultReceipt, Issue: custodyTestIssue, Run: rig.launch.Attempt,
		Launch: rig.launch.Launch, Session: rig.launch.Session, Status: report.Accepted}
}

// restart stops the first daemon before the prompt's result reaches it and starts a second on the same
// store, as boot does (supervisor.restore). The worker then reconnects to the second daemon and says
// it is in no prompt: the turn the first daemon saw start is over. The prompt's result never comes.
func (rig *lostResultRig) restart() {
	rig.t.Helper()
	t, ctx := rig.t, rig.ctx
	saved, found, err := rig.st.ReadClaim(ctx, rig.worker)
	if err != nil || !found || saved.Pending == nil || saved.Pending.ID != rig.launch.BindingID || saved.Pending.Ran {
		t.Fatalf("premise: before the restart the store holds %+v (found %t, %v), want delivery %s not marked ran", saved.Pending, found, err, rig.launch.BindingID)
	}
	rig.sup.stop()
	conns := fake.NewConns()
	sup := newSupervisor(context.Background(), rig.st, "legion", "LEGION", t.TempDir(), quietLogger())
	deps := rig.sup.deps
	deps.Conns, deps.Clock = conns, rig.clock
	sup.deps = deps
	t.Cleanup(sup.stop)
	if _, err := sup.restore(ctx, []supervise.Claim{saved}); err != nil {
		t.Fatalf("restore the worker's claim: %v", err)
	}
	m, held := sup.Machine(rig.worker)
	if !held {
		t.Fatal("the restarted daemon holds no machine for the worker")
	}
	rig.prompts = append(rig.prompts, rig.conn.Prompts()...)
	rig.sup, rig.machine, rig.conn, rig.restarted = sup, m, fake.NewConn(), true
	rig.w.outbox = &outbox{supervisor: sup}
	rig.read("the second daemon restored the claim; the prompt's result is lost")
	conns.Register(rig.worker, rig.conn)
	rig.handle(supervise.StreamHello{Claim: rig.worker, Generation: saved.Generation})
	if c := rig.machine.Claim(); c.State != supervise.StateIdle || c.Pending == nil || c.Pending.ID != rig.launch.BindingID ||
		c.Pending.ConfirmedAt.IsZero() || c.Pending.Ran {
		t.Fatalf("premise: after the worker reconnected the second daemon holds %s with %+v, want idle with delivery %s confirmed and not ran",
			c.State, c.Pending, rig.launch.BindingID)
	}
}

// replay runs the reconciles a snapshot read starts: the settle of reported launches, then the roster
// pass over the task's slot. Each must keep the delivery whose result is owed.
func (rig *lostResultRig) replay(when string) {
	rig.t.Helper()
	if err := rig.w.settleTaskDeliveries(rig.ctx, rig.snapshot); err != nil {
		rig.t.Fatalf("settle the reported launch %s: %v", when, err)
	}
	testwait.Returns(rig.t, "the worker's machine to settle the drop", rig.machine.Wait)
	rig.read("the report reconcile " + when)
	rig.wantHeld("the report reconcile " + when)
	if err := rig.w.launchSelectedTask(rig.ctx, rig.snapshot, rig.slot); err != nil {
		rig.t.Fatalf("the roster pass %s: %v", when, err)
	}
	testwait.Returns(rig.t, "the worker's machine to settle the roster pass", rig.machine.Wait)
	if lostResultPlantSecondLaunch {
		rig.plantSecondLaunch()
	}
	if lostResultPlantSameLaunch {
		if _, err := rig.st.ReserveTaskLaunch(rig.ctx, rig.launch.TaskLaunch, rig.launch.TeamRun, rig.launch.Claim); err != nil {
			rig.t.Fatalf("plant: reserve launch 1 again: %v", err)
		}
	}
	rig.wantHeld("the roster pass " + when)
	rig.wantOneLaunch("the replay " + when)
	rig.read("after the replay " + when)
}

func (rig *lostResultRig) plantSecondLaunch() {
	rig.t.Helper()
	saved := rig.launch
	at := time.Now()
	if err := rig.st.RecordObservedTaskExit(rig.ctx, saved, runtime.Observation{Kind: runtime.Gone, Locator: *saved.ProcessLocator, At: at}); err != nil {
		rig.t.Fatalf("plant: end launch 1: %v", err)
	}
	next := saved.TaskLaunch
	next.Launch++
	if _, err := rig.st.ReserveTaskLaunch(rig.ctx, next, saved.TeamRun, saved.Claim); err != nil {
		rig.t.Fatalf("plant: reserve launch 2: %v", err)
	}
}

// waitOut lets the clock pass the bound of the prompt's result twice. A task the daemon sends again
// must go out as the same delivery of the same attempt and launch.
func (rig *lostResultRig) waitOut(when string) int {
	rig.t.Helper()
	before := len(rig.conn.Prompts())
	for range 2 {
		rig.clock.pass(rig.t, 2*rig.sup.deps.Timeouts.RPC+time.Second)
		testwait.Returns(rig.t, "the worker's machine to settle its timers", rig.machine.Wait)
	}
	repeats := rig.conn.Prompts()[before:]
	first := append(append([]fake.Prompt(nil), rig.prompts...), rig.conn.Prompts()...)[0]
	for _, p := range repeats {
		if p.DeliveryID != rig.launch.BindingID {
			rig.t.Fatalf("%s the task went out again as %+v, want only the same delivery %s", when, p, rig.launch.BindingID)
		}
		if id := lostResultIdentityOf(rig.t, p); id != (lostResultIdentity{Run: rig.launch.Attempt, Launch: rig.launch.Launch, BindingID: rig.launch.BindingID}) {
			rig.t.Fatalf("%s the task went out again naming %+v, want attempt %s launch %d binding %s", when, id, rig.launch.Attempt, rig.launch.Launch, rig.launch.BindingID)
		}
		rig.t.Logf("RAN_RECORD point=%q repeat send=%s message_identical=%t", "after the wait "+when, p.SendID, p.Message == first.Message)
	}
	if rig.restarted && len(repeats) == 0 {
		rig.t.Fatalf("%s the restored-result timer sent nothing again, want the same delivery sent again", when)
	}
	if p := rig.machine.Claim().Pending; p == nil || p.ID != rig.launch.BindingID || p.TaskLaunch == nil || *p.TaskLaunch != rig.launch.TaskLaunch {
		rig.t.Fatalf("%s the worker holds %+v, want delivery %s of attempt %s launch %d", when, p, rig.launch.BindingID, rig.launch.Attempt, rig.launch.Launch)
	}
	rig.t.Logf("RAN_RECORD point=%q repeats=%d", "after the wait "+when, len(repeats))
	rig.wantHeld("the wait " + when)
	rig.wantOneLaunch("the wait " + when)
	rig.replay("after the wait " + when)
	rig.read("after the wait " + when)
	return len(repeats)
}

// wantHeld requires the worker and the store to hold the delivery, its result not yet recorded.
func (rig *lostResultRig) wantHeld(after string) {
	rig.t.Helper()
	if p := rig.machine.Claim().Pending; p == nil || p.ID != rig.launch.BindingID || p.Ran {
		rig.t.Fatalf("after %s the worker holds %+v, want delivery %s held for its owed result", after, p, rig.launch.BindingID)
	}
	var id string
	var ran bool
	var launch []byte
	if err := rig.st.Pool().QueryRow(rig.ctx, `select delivery_id, carried_ran, task_launch from pending_task_deliveries where claim_token = $1`,
		string(rig.worker)).Scan(&id, &ran, &launch); err != nil {
		rig.t.Fatalf("after %s read the worker's delivery row: %v (the row the owed result marks ran is gone)", after, err)
	}
	var stored claim.TaskLaunch
	if err := json.Unmarshal(launch, &stored); err != nil || id != rig.launch.BindingID || ran || stored != rig.launch.TaskLaunch {
		rig.t.Fatalf("after %s the delivery row holds %s ran=%t launch %s (%v), want %s not ran for %+v", after, id, ran, launch, err,
			rig.launch.BindingID, rig.launch.TaskLaunch)
	}
}

// wantOneLaunch names the delivered work from the durable records alone: the attempt has exactly one
// launch, the one whose binding is the delivery and whose number and session Dispatch's stored receipt
// names. It also requires that the daemon asked Dispatch for no other confirmation.
func (rig *lostResultRig) wantOneLaunch(after string) {
	rig.t.Helper()
	rows, err := rig.st.TaskLaunches(rig.ctx, custodyTestIssue, "build")
	if err != nil {
		rig.t.Fatal(err)
	}
	r := rig.snapshot.Attempts[0].Report
	if len(rows) != 1 {
		rig.t.Fatalf("after %s the task has %d launches %+v, want only launch 1: a second launch was reserved", after, len(rows), rows)
	}
	got := rows[0]
	if got.Attempt != rig.launch.Attempt || got.Launch != 1 || got.BindingID != rig.launch.BindingID || got.Claim != rig.worker ||
		got.Session != rig.launch.Session || got.ProcessGeneration != rig.launch.ProcessGeneration ||
		r != nil && (r.ID != lostResultReceipt || r.Run != got.Attempt || r.Launch != got.Launch || r.Session != got.Session) {
		rig.t.Fatalf("after %s the durable launch %+v and the stored receipt %+v do not name the delivered work, binding %s of launch 1",
			after, got, r, rig.launch.BindingID)
	}
	if calls := rig.reserves.calls.Load(); calls != 1 {
		rig.t.Fatalf("after %s ReserveTaskLaunch was called %d times, want only the first launch's call", after, calls)
	}
	if asked := rig.client.confirmationsAsked(); len(asked) != 1 {
		rig.t.Fatalf("after %s the daemon asked Dispatch for the confirmations %v, want only the first", after, asked)
	}
}

// read logs, for one point, every durable row that names the delivery, from a survey of every table in
// the store, and the worker's delivery row and launch rows in full.
func (rig *lostResultRig) read(point string) {
	rig.t.Helper()
	t, ctx, pool := rig.t, rig.ctx, rig.st.Pool()
	rows, err := pool.Query(ctx, `select table_name from information_schema.tables
		where table_schema = current_schema() and table_type = 'BASE TABLE' order by table_name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(tables) == 0 {
		t.Fatalf("RAN_RECORD point=%q survey=UNKNOWN: the store lists no tables", point)
	}
	naming := 0
	for _, table := range tables {
		var found []byte
		if err := pool.QueryRow(ctx, fmt.Sprintf(`select coalesce(jsonb_agg(to_jsonb(x) - 'task'), '[]'::jsonb) from %q x
			where strpos(to_jsonb(x)::text, $1) > 0`, table), rig.launch.BindingID).Scan(&found); err != nil {
			t.Fatalf("survey %s: %v", table, err)
		}
		if string(found) != "[]" {
			naming++
			t.Logf("RAN_RECORD point=%q table=%s rows=%s", point, table, found)
		}
	}
	var claimRow []byte
	if err := pool.QueryRow(ctx, `select to_jsonb(c) - array['boot_token_hash', 'capability_hash'] from claims c where token = $1`,
		string(rig.worker)).Scan(&claimRow); err != nil {
		t.Fatalf("read the worker's claim: %v", err)
	}
	t.Logf("RAN_RECORD point=%q tables=%d naming=%d claim=%s", point, len(tables), naming, claimRow)
	for _, record := range []struct{ table, where, key string }{
		{"task_agent_launches", "issue", custodyTestIssue},
		{"task_issue_custody", "issue", custodyTestIssue},
		{"task_take_requests", "issue", custodyTestIssue},
		{"task_outside_grants", "issue", custodyTestIssue},
		{"workflow_report_launches", "issue", custodyTestIssue},
		{"pending_task_deliveries", "claim_token", string(rig.worker)},
	} {
		var found []byte
		if err := pool.QueryRow(ctx, fmt.Sprintf(`select coalesce(jsonb_agg(to_jsonb(x) - 'task'), '[]'::jsonb) from %q x where %q = $1`,
			record.table, record.where), record.key).Scan(&found); err != nil {
			t.Fatalf("read %s: %v", record.table, err)
		}
		t.Logf("RAN_RECORD point=%q record=%s rows=%s", point, record.table, found)
	}
	receipt, _ := json.Marshal(rig.snapshot.Attempts[0].Report)
	t.Logf("RAN_RECORD point=%q receipt=%s reserves=%d confirmations=%v sends=%d", point, receipt, rig.reserves.calls.Load(),
		rig.client.confirmationsAsked(), len(rig.prompts)+len(rig.conn.Prompts()))
	if naming == 0 {
		t.Fatalf("RAN_RECORD point=%q survey=UNKNOWN: no table names delivery %s, yet launch 1 holds it as its binding", point, rig.launch.BindingID)
	}
}

type lostResultEnd struct {
	name string
	end  func(rig *lostResultRig, repeats int)
}

var lostResultEnds = []lostResultEnd{
	{name: "the result comes", end: func(rig *lostResultRig, repeats int) {
		t := rig.t
		if repeats > 0 {
			// The worker runs the repeated prompt's turn; its result is the one that comes.
			rig.turnStarts()
			rig.handle(supervise.StreamTurnEnd{Claim: rig.worker})
			rig.replay("between the repeat's turn end and its result")
		}
		sent := rig.conn.Prompts()
		if len(sent) == 0 {
			sent = rig.prompts
		}
		last := sent[len(sent)-1]
		before := len(rig.conn.Prompts())
		rig.handle(supervise.StreamPromptResult{Claim: rig.worker, DeliveryID: rig.launch.BindingID, SendID: last.SendID,
			AgentInvoked: true, Status: shimwire.PromptStatusCompleted})
		var ran bool
		if err := rig.st.Pool().QueryRow(rig.ctx, `select carried_ran from pending_task_deliveries where claim_token = $1 and delivery_id = $2`,
			string(rig.worker), rig.launch.BindingID).Scan(&ran); err != nil || !ran {
			t.Fatalf("after the result the delivery row reads ran=%t (%v), want the result recorded on it", ran, err)
		}
		rig.read("the result came and marked the delivery ran")
		if err := rig.w.settleTaskDeliveries(rig.ctx, rig.snapshot); err != nil {
			t.Fatal(err)
		}
		testwait.Returns(t, "the worker's machine to settle the drop", rig.machine.Wait)
		rig.wantEnded("the result", before)
	}},
	{name: "the process ends", end: func(rig *lostResultRig, _ int) {
		t := rig.t
		before := len(rig.conn.Prompts())
		rig.r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
		if err := rig.machine.StopTaskProcess(rig.ctx, rig.launch.ProcessGeneration); err != nil {
			t.Fatal(err)
		}
		testwait.Returns(t, "the worker's machine to settle the process end", rig.machine.Wait)
		rig.read("the worker's process ended with the result owed")
		if err := rig.w.settleTaskDeliveries(rig.ctx, rig.snapshot); err != nil {
			t.Fatal(err)
		}
		testwait.Returns(t, "the worker's machine to settle the drop", rig.machine.Wait)
		rig.wantEnded("the process end", before)
	}},
}

// wantEnded requires the hold to be over: the delivery is retired from the worker and the store, the
// task went out to nobody again, and the delivered work is still named by its one launch and receipt.
func (rig *lostResultRig) wantEnded(after string, prompts int) {
	rig.t.Helper()
	if p := rig.machine.Claim().Pending; p != nil {
		rig.t.Fatalf("after %s and a reconcile the worker still holds %+v, want the hold over", after, p)
	}
	var held bool
	if err := rig.st.Pool().QueryRow(rig.ctx, `select exists (select 1 from pending_task_deliveries where claim_token = $1)`,
		string(rig.worker)).Scan(&held); err != nil || held {
		rig.t.Fatalf("after %s and a reconcile the store holds a delivery for the worker (%v), want it retired", after, err)
	}
	if sent := rig.conn.Prompts()[prompts:]; len(sent) != 0 {
		rig.t.Fatalf("after %s the task went out again: %+v", after, sent)
	}
	rig.wantOneLaunch(after)
	rig.read("the hold ended with " + after)
}

// A report reconcile or an idle reconcile that runs between a turn's end and its prompt's result keeps
// the delivery row the result marks ran.
func TestAReportReconcileBetweenATurnsEndAndItsResultKeepsTheDelivery(t *testing.T) {
	t.Parallel()
	for _, end := range lostResultEnds {
		t.Run(end.name, func(t *testing.T) {
			t.Parallel()
			rig := newLostResultRig(t, nil)
			rig.turnStarts()
			rig.handle(supervise.StreamTurnEnd{Claim: rig.worker})
			if c := rig.machine.Claim(); c.State != supervise.StateIdle || c.Pending == nil || c.Pending.Ran {
				t.Fatalf("premise: after the turn's end the worker is %s holding %+v, want idle with the result owed", c.State, c.Pending)
			}
			rig.reportHeld()
			rig.read("the turn ended; Dispatch holds the report; the result is owed")
			rig.replay("between the turn's end and its result")
			end.end(rig, rig.waitOut("for the owed result"))
		})
	}
}

// A daemon that stops after Dispatch holds the report and before the prompt's result reaches it loses
// that result. The restarted daemon holds the delivery, sends it again only as the same launch, and ends
// the hold when a result comes or the process ends.
func TestALostResultIsHeldAcrossARestartAndRepeatedOnlyAsTheSameLaunch(t *testing.T) {
	t.Parallel()
	for _, end := range lostResultEnds {
		t.Run(end.name, func(t *testing.T) {
			t.Parallel()
			rig := newLostResultRig(t, stillClock{})
			rig.turnStarts()
			rig.reportHeld()
			rig.read("the turn started; Dispatch holds the report; the first daemon stops")
			rig.restart()
			rig.read("the worker reconnected; the turn is over; the result is lost")
			rig.replay("after the restart")
			end.end(rig, rig.waitOut("after the restart"))
		})
	}
}

// lostResultNextAttempt is the next attempt Dispatch makes of the task after the first attempt's report.
// It names the same agent, so the roster pass over it reaches the worker that holds the first attempt's
// delivery.
const lostResultNextAttempt = "c1d2e3f4-a5b6-4c7d-8e9f-0a1b2c3d4e5f"

// A roster pass over the slot's next attempt finds the worker holding the reported first attempt's
// delivery, its result owed (runSelectedTask, task_launch.go: "A reported task's drop waits for its
// turn's result"). Every pass keeps that delivery and reserves no launch until the result comes, with and
// without a daemon restart before the pass.
func TestARosterPassOverTheNextAttemptKeepsTheReportedDeliveryWhoseResultIsOwed(t *testing.T) {
	t.Parallel()
	for _, restart := range []bool{false, true} {
		name := "no restart"
		if restart {
			name = "after a restart"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var first supervise.Clock
			if restart {
				first = stillClock{}
			}
			rig := newLostResultRig(t, first)
			rig.turnStarts()
			if restart {
				rig.reportHeld()
				rig.restart()
			} else {
				rig.handle(supervise.StreamTurnEnd{Claim: rig.worker})
				rig.reportHeld()
			}
			next := rig.snapshot.Attempts[0]
			next.ID, next.Report = lostResultNextAttempt, nil
			rig.snapshot.Attempts[0].Current = false
			rig.snapshot.Attempts = append(rig.snapshot.Attempts, next)
			rig.slot.Attempt = lostResultNextAttempt
			rig.read("Dispatch made the next attempt; the first attempt's report is held; its result is owed")
			if err := rig.w.launchSelectedTask(rig.ctx, rig.snapshot, rig.slot); err != nil {
				t.Fatalf("the roster pass over the next attempt: %v", err)
			}
			testwait.Returns(t, "the worker's machine to settle the roster pass", rig.machine.Wait)
			rig.wantHeld("the roster pass over the next attempt")
			rig.wantOneLaunch("the roster pass over the next attempt")
			rig.read("after the roster pass over the next attempt")
			rig.replay("over the next attempt")
			lostResultEnds[0].end(rig, rig.waitOut("over the next attempt"))
		})
	}
}

func TestNativeAcceptanceRetriesItsFirstBriefAfterPlanEdit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const repository = "acme/widgets"
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	parent := createScratchDispatchIssue(t, board.base, "legion")
	dispatchCall(t, board.base, http.MethodPatch, "/api/v2/projects/LEGION", map[string]string{"default_repository": repository}, nil)
	child := createBlockersIssue(t, board.base, "LEGION", "Delegated ledger reconciliation", parent, nil)
	setDispatchStatus(t, board.base, parent, "in_progress")
	setDispatchStatus(t, board.base, child, "in_progress")
	client := typedPlanDispatchClient(t, config.Config{Project: "LEGION", DispatchURL: board.base})

	pool := isolatedOutboxPool(t)
	if _, err := pool.Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'Accept ledger reconciliation', 'admitted', 1, 'in_progress', 'A', 1)`, parent); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, parent); err != nil {
		t.Fatal(err)
	}
	st := openOutboxStore(t, pool)
	rig := newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store = st, st
	w := &workflowRuntime{pool: pool, bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: rig.project,
		records: record.NewStore(), outbox: &outbox{supervisor: rig.sup}, log: quietLogger(), now: time.Now}
	rig.sup.deps.TaskText = w.taskText
	lifecycle, err := st.OpenTreeLifecycle(ctx, rig.project, parent, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := claim.NewToken(rig.project, parent, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{Token: owner, Project: rig.project,
		Issue: parent, Tree: parent, TreeEpoch: lifecycle.Epoch, Role: claim.RoleArchitect, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	rig.conns.Register(owner, conn)
	rig.rt.ScriptPodRepository(owner, repository)
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: owner}); err != nil {
		t.Fatal(err)
	}
	rig.sayReady(owner, machine)
	architect := machine.Claim()
	session, model := architect.Session, architect.SessionRun.WorkerModel
	if err := client.PutRoleHolders(ctx, parent, []dispatch.RoleHolder{{Role: "architect", Session: session, Claim: string(owner)}}); err != nil {
		t.Fatal(err)
	}
	pass := func(view dispatch.WorkflowSnapshot) {
		t.Helper()
		if err := w.applyTaskSnapshot(ctx, view, client, nil); err != nil {
			t.Fatalf("reconcile the selected acceptance: %v", err)
		}
		testwait.Returns(t, "the architect's prompt send to settle", machine.Wait)
	}
	read := func() dispatch.WorkflowSnapshot { return readTypedPlan(t, client, parent) }
	starts := func() int { return len(rig.rt.CallsOf("Spawn")) + len(rig.rt.CallsOf("Resume")) }
	initialStarts := starts()
	const firstText = "Check the original ledger receipt."
	const changedText = "Check the revised ledger receipt."
	const nextText = "Compare the later totals with the published ledger."
	planRef := dispatch.DocumentRef(parent, false, "plan-md") + "#b-"
	authored := fmt.Sprintf(`:::plan_task{#delegated role="implementer" issue="dispatch://%s"}
Use the original child's verified result.
:::

:::plan_task{#accept role="acceptance" agent="owner" needs="%sdelegated"}
%s
:::
`, child, planRef, firstText)
	var artifact struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	path := "/api/v1/issues/" + parent + "/artifacts"
	dispatchCall(t, board.base, http.MethodPost, path, map[string]string{"name": "plan.md", "content": authored}, &artifact)
	planID := uuid.NewString()
	tasks := []dispatch.WorkflowTask{
		{ID: "delegated", Role: "implementer", ChildIssue: child, Needs: []string{}, Merges: new(false)},
		{ID: "accept", Role: "acceptance", Agent: "owner", Needs: []string{planRef + "delegated"}},
	}
	selectVersion := func(version int) {
		t.Helper()
		_, err := client.PutTaskPlan(ctx, parent, planID, dispatch.TaskPlanWrite{
			Generation: 1, Source: "owner", Group: "owner",
			PlanDocument: &dispatch.PlanDocument{ArtifactID: artifact.Artifact.ID, Version: version}, Tasks: tasks,
		})
		if err != nil {
			t.Fatalf("select acceptance version %d: %v", version, err)
		}
	}
	selectVersion(1)
	pass(read())
	if held := typedPlanSlot(t, read(), "accept"); held.Ready || held.Attempt != "" || len(conn.Prompts()) != 0 {
		t.Fatalf("the architect received acceptance before the delegated child closed: %+v", held)
	}

	closeChild := func() (dispatch.CloseRecord, error) {
		reading := readTypedPlan(t, client, child)
		return client.RequestClose(ctx, child, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: reading.Revision})
	}
	var refused *dispatch.Error
	if _, err := closeChild(); !errors.As(err, &refused) || refused.Code != "CLOSE_DELIVERY_MISSING" {
		t.Fatalf("verified close before the child's protected merge = %v", err)
	}
	recordScratchProtectedMerge(t, board.database, child)
	if merged := readTypedPlan(t, client, child); !merged.Open || !slices.ContainsFunc(merged.PullRequests, func(pull dispatch.WorkflowPull) bool {
		return pull.Repository == repository && pull.Number == 42 && pull.State == "merged" && pull.Base == "main" &&
			pull.Protected && pull.Merge == strings.Repeat("b", 40)
	}) {
		t.Fatalf("the isolated protected merge is not on the original open child: %+v", merged.PullRequests)
	}
	closed, err := closeChild()
	if err != nil || closed.Issue != child || closed.Outcome != "closed" {
		t.Fatalf("verify close of the child after its merge: %+v, %v", closed, err)
	}
	childView := readTypedPlan(t, client, child)
	if childView.Open || childView.Status != "done" || childView.People == nil ||
		childView.People.Status.Changed == nil || childView.People.Status.Changed.EventID <= 0 {
		t.Fatalf("Dispatch has no verified child-close event: %+v", childView.People)
	}
	evidence := strconv.FormatInt(childView.People.Status.Changed.EventID, 10)
	wantInput := dispatch.WorkflowDependencyInput{Issue: child, Evidence: evidence}
	ready := read()
	if slot := typedPlanSlot(t, ready, "accept"); !slot.Ready || slot.Attempt != "" || !slices.Equal(slot.DependencyInputs, []dispatch.WorkflowDependencyInput{wantInput}) {
		t.Fatalf("verified close did not release acceptance with child receipt %s/%s: %+v", child, evidence, slot)
	}
	pass(ready)
	taken := read()
	slot := typedPlanSlot(t, taken, "accept")
	if attempt, found := taskAttemptOf(taken, slot.Attempt); !slot.LaunchReady || !found || !slices.Equal(attempt.Definition.DependencyInputs, []dispatch.WorkflowDependencyInput{wantInput}) {
		t.Fatalf("the acceptance attempt did not keep the child's verified close: %+v / %+v", slot, attempt)
	}
	conn.FailPrompt(runtime.ErrPromptUnanswered)
	pass(taken)
	prompts := conn.Prompts()
	launch, found, err := st.LatestTaskLaunch(ctx, parent, slot.Key, slot.Attempt)
	if err != nil || !found || launch.Claim != owner || launch.Session != session || launch.ProcessGeneration == 0 ||
		launch.BindingID == "" || len(prompts) != 1 || prompts[0].DeliveryID != launch.BindingID ||
		!strings.Contains(prompts[0].Message, firstText) || starts() != initialStarts {
		t.Fatalf("the original acceptance was not first sent to the existing architect: launch %+v (%v), prompts %+v", launch, err, prompts)
	}
	first := prompts[0]
	if got := lostResultIdentityOf(t, first); got != (lostResultIdentity{Run: launch.Attempt, Launch: launch.Launch, BindingID: launch.BindingID}) {
		t.Fatalf("the first brief names report identity %+v, want the daemon's saved launch %+v", got, launch)
	}
	if c := machine.Claim(); c.Pending == nil || c.Pending.ID != first.DeliveryID || c.Pending.SendFailures != 1 || !c.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the lost first answer did not leave the same unread delivery: %+v", c.Pending)
	}
	original, found := taskAttemptOf(read(), launch.Attempt)
	if !found || len(original.Launches) != 1 {
		t.Fatalf("Dispatch did not confirm exactly one original launch: %+v", original.Launches)
	}
	confirmed := original.Launches[0]
	if confirmed.Number != launch.Launch || confirmed.Session != session || confirmed.Agent != string(claim.RoleArchitect) ||
		confirmed.Placement == nil || confirmed.ReportWriteRoute != report.DurableWriteRoute {
		t.Fatalf("Dispatch did not confirm the original architect's placement and report route: %+v", confirmed)
	}

	var current struct {
		Token string `json:"token"`
	}
	dispatchCall(t, board.base, http.MethodGet, path+"/plan-md/text", nil, &current)
	if current.Token == "" {
		t.Fatal("the original plan has no edit precondition")
	}
	edited := strings.Replace(authored, firstText, changedText, 1) + fmt.Sprintf(`
:::plan_task{#later role="acceptance" agent="owner" needs="%saccept"}
%s
%s
:::
`, planRef, changedText, nextText)
	var version struct {
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	dispatchCall(t, board.base, http.MethodPost, path, map[string]any{
		"name": "plan.md", "content": edited, "precondition": map[string]string{"document": current.Token},
	}, &version)
	if version.Version.Number != 2 {
		t.Fatalf("the edit wrote plan version %d, want 2", version.Version.Number)
	}
	tasks = append(tasks, dispatch.WorkflowTask{ID: "later", Role: "acceptance", Agent: "owner", Needs: []string{planRef + "accept"}})
	selectVersion(2)
	selected := read()
	if selected.Plan == nil || selected.Plan.ID != planID || selected.Plan.Version == nil || *selected.Plan.Version != 2 ||
		typedPlanSlot(t, selected, "accept").Attempt != launch.Attempt || typedPlanSlot(t, selected, "later").Attempt != "" ||
		!slices.ContainsFunc(selected.Plan.Tasks, func(task dispatch.WorkflowTask) bool {
			return task.ID == "accept" && strings.TrimSpace(task.Text) == changedText
		}) {
		t.Fatalf("the edited plan did not retain the same acceptance and change its instructions: %+v", selected.Plan)
	}
	conn.FailPrompt(nil)
	pass(selected)
	prompts = conn.Prompts()
	if len(prompts) != 2 || prompts[1].SendID == first.SendID || prompts[1].DeliveryID != first.DeliveryID ||
		prompts[1].Message != first.Message || starts() != initialStarts {
		t.Fatalf("the retried acceptance changed the delivery or first brief: first %+v, sends %+v", first, prompts)
	}
	replayed, found, err := st.LatestTaskLaunch(ctx, parent, slot.Key, slot.Attempt)
	if err != nil || !found || replayed.TaskLaunch != launch.TaskLaunch || replayed.TaskLaunchProof != launch.TaskLaunchProof ||
		replayed.Claim != owner || replayed.Session != session || replayed.ProcessGeneration != launch.ProcessGeneration {
		t.Fatalf("the daemon replayed different launch custody: first %+v, replayed %+v (%v)", launch, replayed, err)
	}
	t.Logf("replayed launch %s/%d and binding %s with identical prompt bytes", launch.Attempt, launch.Launch, launch.BindingID)
	if !strings.Contains(first.Message, "Dependency "+child+".") ||
		!strings.Contains(first.Message, "](/api/v1/issues/"+child+"/events?ids="+evidence+")") {
		t.Errorf("the first and retried acceptance omitted the scoped verified child-close receipt %s/%s: %q", child, evidence, first.Message)
	}

	c := machine.Claim()
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: owner, DeliveryID: launch.BindingID}); err != nil {
		t.Fatal(err)
	}
	if begun := machine.Claim(); begun.State != supervise.StateWorking || begun.Session != session || begun.Pending == nil ||
		begun.Pending.ID != launch.BindingID || begun.Pending.ConfirmedAt.IsZero() || begun.SessionRun.WorkerModel != model {
		t.Fatalf("the accepted turn changed the architect's binding, session or model: pending %+v, session %q, model %q",
			begun.Pending, begun.Session, begun.SessionRun.WorkerModel)
	}
	attempt, found := taskAttemptOf(read(), launch.Attempt)
	if !found || len(attempt.Launches) != 1 {
		t.Fatalf("Dispatch did not keep just the original launch: %+v", attempt.Launches)
	}
	saved := attempt.Launches[0]
	if saved.Number != confirmed.Number || saved.Session != confirmed.Session || saved.Agent != confirmed.Agent ||
		saved.Placement == nil || *saved.Placement != *confirmed.Placement || saved.ReportWriteRoute != confirmed.ReportWriteRoute {
		t.Fatalf("Dispatch changed the original confirmed launch: first %+v, after retry %+v", confirmed, saved)
	}
	facts := report.Facts{Summary: "The architect accepted the ledger.", Verdict: "pass", Commit: saved.Placement.Revision}
	receipt, err := client.SubmitRunReport(ctx, parent, launch.Attempt, report.Submission{
		Launch: launch.Launch, BindingID: launch.BindingID, Session: session, Facts: facts,
	})
	if err != nil || !receipt.ForLaunch(parent, launch.Attempt, launch.Launch, session) || receipt.Status != report.Accepted ||
		receipt.Summary != facts.Summary || receipt.Verdict != facts.Verdict || receipt.Commit != facts.Commit || receipt.Body != "" {
		t.Fatalf("the accepted turn did not settle the original launch: %+v (%v)", receipt, err)
	}
	for _, event := range []supervise.Event{
		supervise.StreamTurnEnd{Claim: owner, Generation: c.Generation},
		supervise.StreamPromptResult{Claim: owner, DeliveryID: launch.BindingID, SendID: prompts[1].SendID, Generation: c.Generation,
			AgentInvoked: true, Status: shimwire.PromptStatusCompleted},
	} {
		if err := machine.Handle(ctx, event); err != nil {
			t.Fatalf("settle the original accepted turn with %T: %v", event, err)
		}
	}
	pass(read())
	pass(read())
	view := read()
	later := typedPlanSlot(t, view, "later")
	newLaunch, found, err := st.LatestTaskLaunch(ctx, parent, later.Key, later.Attempt)
	prompts = conn.Prompts()
	if err != nil || !found || newLaunch.Attempt == launch.Attempt || newLaunch.BindingID == launch.BindingID ||
		newLaunch.Claim != owner || newLaunch.Session != session || newLaunch.ProcessGeneration != launch.ProcessGeneration ||
		len(prompts) != 3 || prompts[2].DeliveryID != newLaunch.BindingID || !strings.Contains(prompts[2].Message, changedText) ||
		!strings.Contains(prompts[2].Message, nextText) || starts() != initialStarts {
		t.Fatalf("the architect did not receive just one new brief from version 2: launch %+v (%v), prompts %+v", newLaunch, err, prompts)
	}
	if current := machine.Claim().SessionRun.WorkerModel; current != model {
		t.Fatalf("the later brief changed the architect's model from %q to %q", model, current)
	}
}
