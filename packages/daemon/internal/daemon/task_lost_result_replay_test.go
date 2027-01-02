package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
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
	_, err = st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: worker, Project: r.project, Issue: custodyTestIssue,
		Tree: custodyTestIssue, Role: claim.RoleArchitect, State: supervise.StateQueued})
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
	// The launch confirms once, and once more to name the branch that its brief gives
	// (report.Binding.Branch), which the daemon records only after the first answer.
	if asked := client.confirmationsAsked(); len(asked) != 2 || asked[0] != asked[1] {
		t.Fatalf("premise: the launch asked Dispatch for %v, want its confirmation and the one that names its branch", asked)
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
	if asked := rig.client.confirmationsAsked(); len(asked) != 2 {
		rig.t.Fatalf("after %s the daemon asked Dispatch for the confirmations %v, want only the first launch's two", after, asked)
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
