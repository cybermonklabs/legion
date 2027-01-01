//go:build linux

package sim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/clock/clocktest"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/driver"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	execcmd "github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	simLease = 1200 * time.Millisecond
	simRenew = 200 * time.Millisecond
	simStop  = 800 * time.Millisecond
	simTick  = 25 * time.Millisecond
)

type plan struct {
	name                                      string
	inputs                                    []string
	dropAck                                   map[string]bool
	toolTime                                  time.Duration
	calls, maxCalls                           int
	killBefore, killAfter, pauseAt, dropWrite int
	faultAcquire                              int
	killOnStart, pauseOnStart                 int
	restartAt, loseAt, cancelAt               int
	modelFault                                int
	reach                                     []string
	acquires                                  int
	dupInTurn                                 string
	// stop asks for a stop once the schedule is otherwise idle and waits for it to complete.
	stop bool
	// replayReport sends the first drained processes_ended again under its challenge, once
	// unchanged and once with another cutoff, and records what the log answered.
	replayReport bool
	// holdConsume holds the call's ConsumeLaunchTicket, the one carrying the reaper's tuple, until
	// a stop is pending, then lets it through for the log to refuse. The reaper is up and handed
	// off, and nothing of the call is ever cloned. A missing Toolwrap path is not this case: the
	// reaper clones a child whose exec then fails (strace, 2026-12-27).
	holdConsume bool
	// holdNth is which call consume holdConsume holds (1, the first, when zero).
	holdNth int
	// resumeInputs are delivered after the first stop completes, as fresh authorized work on the
	// same session; the schedule then waits for a second stop to complete.
	resumeInputs []string
	// spawn makes each tool leave a held child and an escaped descendant behind it (tools.resolve),
	// and starts an unrelated process outside the session that the stop must leave running.
	spawn bool
	// settlements, when positive, is the exact number of evidence_settled rows the run must hold.
	settlements int
	// killReaper makes loseAt a machine loss: the generation's reaper is killed with the record,
	// because a new executor over the same directory otherwise adopts the live reaper and nothing
	// is lost (ImplA4, e5ddb7657ce8: the socket path is sha256(Config.Dir), not the record dir).
	killReaper bool
}

func (p plan) faults() []string {
	var out []string
	for name, n := range map[string]int{
		"killBefore": p.killBefore, "killAfter": p.killAfter, "pauseAt": p.pauseAt, "dropWrite": p.dropWrite,
		"killOnStart": p.killOnStart, "pauseOnStart": p.pauseOnStart,
		"restartAt": p.restartAt, "loseAt": p.loseAt, "cancelAt": p.cancelAt, "modelFault": p.modelFault,
		"stop": boolInt(p.stop), "replayReport": boolInt(p.replayReport),
		"resume": boolInt(len(p.resumeInputs) > 0), "stop2": boolInt(len(p.resumeInputs) > 0),
	} {
		if n > 0 {
			out = append(out, name)
		}
	}
	for u, drop := range p.dropAck {
		if drop {
			out = append(out, "dropAck:"+u)
		}
	}
	slices.Sort(out)
	return out
}

var savedPlans = []plan{
	{name: "kill-during-tool", inputs: []string{"u1"}, toolTime: 1500 * time.Millisecond, calls: 1, maxCalls: 1, killOnStart: 1,
		reach: []string{"tool_result:ok"}, acquires: 2},
	{name: "kill-after-reply", inputs: []string{"u1"}, toolTime: 300 * time.Millisecond, calls: 1, maxCalls: 1, killAfter: 3,
		reach: []string{"tool_result:ok"}, acquires: 2},
	{name: "kill-before-commit", inputs: []string{"u1", "u2"}, toolTime: 200 * time.Millisecond, calls: 1, maxCalls: 2, killBefore: 2,
		reach: []string{"turn_ended:done"}, acquires: 2},
	{name: "pause-past-lease", inputs: []string{"u1"}, toolTime: 3 * time.Second, calls: 1, maxCalls: 1, pauseOnStart: 1,
		reach: []string{"tool_result:ok"}, acquires: 2},
	{name: "lost-record", inputs: []string{"u1"}, toolTime: 3 * time.Second, calls: 1, maxCalls: 1, loseAt: 1,
		reach: []string{"tool_result:may_have_run"}, acquires: 2},
	{name: "executor-restart", inputs: []string{"u1"}, toolTime: time.Second, calls: 2, maxCalls: 2, restartAt: 1,
		reach: []string{"tool_result:ok"}},
	{name: "duplicate-input", inputs: []string{"u1", "u2", "u1"}, dropAck: map[string]bool{"u2": true}, toolTime: time.Second, calls: 1, maxCalls: 2,
		reach: []string{"input", "turn_ended:done"}, dupInTurn: "u1"},
	{name: "cancel-running", inputs: []string{"u1"}, toolTime: 5 * time.Second, calls: 2, maxCalls: 2, cancelAt: 1,
		reach: []string{"cancel_applied", "tool_result:cancelled", "turn_ended:cancelled"}},
	{name: "lost-write-reply", inputs: []string{"u1"}, toolTime: 300 * time.Millisecond, calls: 1, maxCalls: 1, dropWrite: 2,
		reach: []string{"tool_result:ok"}},
}

// stopPlans are the Stop schedules. They complete only where the executor has a delegated cgroup
// v2 subtree (LEGION_TEST_CGROUP_ROOT) in which its reaper can take a drain challenge, kill and
// observe the group empty: the hosted guest //packages/daemon/internal/agentsession/sim:stop_guest,
// run by //packages/daemon/internal/agentsession/credentialtest:stop_test. Elsewhere the executor
// pins its own cgroup as a shared scope, EndProcesses refuses, and these schedules fail there.
var stopPlans = []plan{
	// A generation whose reaper is up and forks nothing. The reaper's live identity is read against
	// its handoff ticket, with no process having the reaper as its parent, before the call's consume
	// is let through under the pending stop. The call ends not_started with no tool_started, and the
	// stop's drained report has cutoff 0.
	{name: "stop-reaper-no-tool", inputs: []string{"u1"}, toolTime: 300 * time.Millisecond, calls: 1, maxCalls: 1,
		holdConsume: true, stop: true, settlements: 1,
		reach: []string{"tool_result:not_started", "processes_ended", "evidence_settled", "stop_complete"}},
	// The positive leg. The tool leaves a held child and an escaped descendant in its call leaf,
	// both observed running before the stop and gone after it, while an unrelated process the test
	// started outside the session runs before and after. The drained report answers its challenge
	// once: the same body again writes nothing, and a different body under it is refused with
	// stale_report.
	{name: "stop-replayed-report", inputs: []string{"u1"}, toolTime: 300 * time.Millisecond, calls: 1, maxCalls: 1,
		stop: true, replayReport: true, spawn: true, settlements: 1,
		reach: []string{"tool_result:ok", "processes_ended", "evidence_settled", "stop_complete"}},
	// The machine loses its record and its reaper while the tool runs: the executor's EndProcesses
	// answers that incarnation lost and writes no evidence for it, the log records processes_lost,
	// and only after the instance is retired does the group kill and its report let the stop end.
	// Nothing is asserted about emptiness before that kill: the killed reaper's tools are
	// reparented, not gone.
	{name: "stop-after-lost-generation", inputs: []string{"u1"}, toolTime: 3 * time.Second, calls: 1, maxCalls: 1,
		loseAt: 1, killReaper: true, stop: true, acquires: 2,
		reach: []string{"tool_result:may_have_run", "processes_lost", "processes_ended", "stop_complete"}},
	// Main's cutoff counterexample on real code, in one session and one executor incarnation. The
	// first generation's call starts after the turn's own rows, its tool ends, and a stop drains,
	// discharges and completes. The session then takes fresh work: generation 2 reserves its reaper,
	// and the second call's consume is held until a second stop is pending, so generation 2 starts
	// nothing. Its reaper report must carry cutoff 0, not generation 1's start sequence and not a
	// count, and the aggregate settlement must reach past generation 2's reservation.
	{name: "stop-second-generation-no-start", inputs: []string{"u1"}, resumeInputs: []string{"u2"},
		toolTime: 300 * time.Millisecond, calls: 1, maxCalls: 2, holdConsume: true, holdNth: 2, stop: true, settlements: 2,
		reach: []string{"tool_result:ok", "tool_result:not_started", "processes_ended", "evidence_settled", "stop_complete"}},
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

var sweepShapes = []struct {
	plan
	writes int
}{
	{plan: plan{name: "one-call", inputs: []string{"u1"}, toolTime: 300 * time.Millisecond, calls: 1, maxCalls: 1}, writes: 5},
	{plan: plan{name: "two-calls", inputs: []string{"u1"}, toolTime: 300 * time.Millisecond, calls: 2, maxCalls: 2}, writes: 6},
	{plan: plan{name: "lost-record", inputs: []string{"u1"}, toolTime: 3 * time.Second, calls: 1, maxCalls: 1, loseAt: 1, faultAcquire: 2,
		reach: []string{"tool_result:may_have_run"}}, writes: 3},
}

func randomPlan(seed uint64) plan {
	rng := rand.New(rand.NewPCG(seed, 0x9156))
	p := plan{name: fmt.Sprintf("seed-%d", seed), dropAck: map[string]bool{}}
	n := 1 + rng.IntN(3)
	for i := 1; i <= n; i++ {
		u := fmt.Sprintf("u%d", i)
		p.inputs = append(p.inputs, u)
		if rng.IntN(3) == 0 {
			p.dropAck[u] = true
		}
	}
	if rng.IntN(2) == 0 {
		p.inputs = append(p.inputs, p.inputs[rng.IntN(len(p.inputs))])
	}
	rng.Shuffle(len(p.inputs), func(i, j int) { p.inputs[i], p.inputs[j] = p.inputs[j], p.inputs[i] })
	p.toolTime = time.Duration(50+rng.IntN(1500)) * time.Millisecond
	p.calls, p.maxCalls = 1+rng.IntN(2), 1+rng.IntN(3)
	if rng.IntN(2) == 0 {
		p.modelFault = 1 + rng.IntN(2)
	}
	onStart := p.modelFault != 1
	switch rng.IntN(6) {
	case 0:
		p.killBefore = 1 + rng.IntN(3)
	case 1:
		p.killAfter = 1 + rng.IntN(3)
	case 2:
		p.pauseAt = 1 + rng.IntN(3)
	case 3:
		p.dropWrite = 1 + rng.IntN(3)
	case 4:
		if onStart {
			p.killOnStart = 1
		} else {
			p.killAfter = 1 + rng.IntN(3)
		}
	case 5:
		if onStart {
			p.pauseOnStart = 1
		} else {
			p.pauseAt = 1 + rng.IntN(3)
		}
	}
	if onStart {
		if rng.IntN(2) == 0 {
			p.restartAt = 1
		}
		if rng.IntN(2) == 0 {
			p.loseAt = 1
		}
		if rng.IntN(3) == 0 {
			p.cancelAt = 1
		}
	}
	if p.cancelAt > 0 && p.modelFault == 2 {
		p.modelFault = 0
	}
	if p.killOnStart > 0 || p.pauseOnStart > 0 {
		p.toolTime = max(p.toolTime, 1500*time.Millisecond)
	}
	return p
}

type fakeModel struct {
	t    *testing.T
	w    *simWorld
	plan plan

	mu       sync.Mutex
	asked    int
	calls    int
	requests []request
}

func (m *fakeModel) call(ctx context.Context, req agentloop.CallRequest) (agentloop.CallResult, error) {
	if err := ctx.Err(); err != nil {
		return agentloop.CallResult{}, err
	}
	msgs := slices.Concat(req.History, req.Input)
	var mayHaveRun []string
	for _, msg := range msgs {
		for _, b := range msg.Blocks {
			if b.Kind != agentloop.ToolResultBlock {
				continue
			}
			text := b.Text
			for _, part := range b.Content {
				text += part.Text
			}
			if strings.Contains(text, "may have run") {
				mayHaveRun = append(mayHaveRun, b.ToolCallID)
			}
		}
	}
	head, err := m.w.head(ctx)
	if err != nil {
		if ctx.Err() == nil {
			m.t.Errorf("read the log's head for a model request: %v", err)
		}
		return agentloop.CallResult{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.asked++
	m.requests = append(m.requests, request{head: head, mayHaveRun: mayHaveRun})
	res := agentloop.CallResult{Step: agentloop.Step{Model: req.Model.ID}}
	if m.asked == m.plan.modelFault {
		m.w.fire("modelFault")
		return agentloop.CallResult{Fault: agentloop.FaultProviderError, Detail: "the simulation's provider failed", Status: 500}, nil
	}
	userLast := len(msgs) > 0 && msgs[len(msgs)-1].Role == agentloop.User
	if userLast && m.calls < m.plan.maxCalls {
		for range m.plan.calls {
			if m.calls >= m.plan.maxCalls {
				break
			}
			m.calls++
			token := fmt.Sprintf("tok%d", m.calls)
			if m.plan.spawn {
				token = fmt.Sprintf("spawn%d", m.calls)
			}
			args, _ := json.Marshal(map[string]string{"command": token})
			res.Step.Blocks = append(res.Step.Blocks, agentloop.Block{Kind: agentloop.ToolCallBlock, ToolCallID: fmt.Sprintf("call_%d", m.calls), Name: "bash", Input: args})
		}
		res.Step.Finish = "tool-calls"
		return res, nil
	}
	res.Step.Blocks = []agentloop.Block{{Kind: agentloop.TextBlock, Text: "done"}}
	res.Step.Finish = "stop"
	return res, nil
}

func (m *fakeModel) seen() []request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.requests)
}

func TestSimModelDoesNotSendCanceledRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	m := &fakeModel{t: t}
	if _, err := m.call(ctx, agentloop.CallRequest{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("the canceled model attempt returned %v", err)
	}
	if got := m.seen(); len(got) != 0 {
		t.Fatalf("the simulator recorded %d requests after cancellation", len(got))
	}
}

type simDriver struct {
	name  string
	w     *simWorld
	d     *driver.Driver
	clock *clocktest.Fake
	stop  context.CancelFunc
	done  chan struct{}

	dead     atomic.Bool
	paused   atomic.Bool
	wake     chan struct{}
	wakeOnce sync.Once
	writes   atomic.Int64
	epoch    atomic.Int64
	loaded   atomic.Bool

	killBefore, killAfter, pauseAt, dropWrite atomic.Int64
}

var errLost = errors.New("sim: the answer to this call was lost")

func (s *simDriver) enter() error {
	if s.paused.Load() {
		<-s.wake
	}
	if s.dead.Load() {
		return errCrash
	}
	return nil
}

func (s *simDriver) resume() {
	s.wakeOnce.Do(func() { close(s.wake) })
	s.paused.Store(false)
}

func (s *simDriver) kill() {
	s.dead.Store(true)
	s.resume()
	s.stop()
}

type driverLog struct {
	sessionlog.Log
	s *simDriver
}

// AcquireLease takes only the schedule's own session: the schedules of one test share a database,
// and an earlier one's session is no work of this schedule's drivers.
func (l *driverLog) AcquireLease(ctx context.Context, sid uuid.UUID, owner string, alone bool) (sessionlog.Taken, error) {
	if err := l.s.enter(); err != nil {
		return sessionlog.Taken{}, err
	}
	if sid != l.s.w.sid {
		return sessionlog.Taken{}, sessionlog.ErrHeld
	}
	taken, err := l.Log.AcquireLease(ctx, sid, owner, alone)
	if err == nil {
		l.s.epoch.Store(taken.Epoch)
		l.s.loaded.Store(false)
		l.s.w.acquired(l.s, taken.Epoch)
	}
	return taken, err
}

// Load keeps, for the first load after each acquire, the started calls with no result it shows.
func (l *driverLog) Load(ctx context.Context, sid uuid.UUID) (sessionlog.Snapshot, error) {
	if err := l.s.enter(); err != nil {
		return sessionlog.Snapshot{}, err
	}
	snap, err := l.Log.Load(ctx, sid)
	if err == nil && sid == l.s.w.sid && l.s.loaded.CompareAndSwap(false, true) {
		l.s.w.loadedAt(l.s.epoch.Load(), unfinishedStarted(snap))
	}
	return snap, err
}

func (l *driverLog) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	if err := l.s.enter(); err != nil {
		return nil, err
	}
	n := l.s.writes.Add(1)
	if n == l.s.pauseAt.Load() {
		l.s.w.fire("pauseAt")
		l.s.paused.Store(true)
		if err := l.s.enter(); err != nil {
			return nil, err
		}
	}
	if n == l.s.killBefore.Load() {
		l.s.w.fire("killBefore")
		l.s.kill()
		return nil, errCrash
	}
	for _, ev := range evs {
		if ev.Kind == event.KindToolResult {
			if b, err := event.Decode[event.ToolResult](ev.Body); err == nil && b.Status == event.StatusMayHaveRun {
				l.s.w.marking(b.CallID)
			}
		}
	}
	seqs, err := l.Log.Write(ctx, sid, epoch, evs...)
	switch {
	case err != nil:
		return seqs, err
	case n == l.s.killAfter.Load():
		l.s.w.fire("killAfter")
		l.s.kill()
		return nil, errCrash
	case n == l.s.dropWrite.Load():
		l.s.w.fire("dropWrite")
		return nil, errLost
	}
	return seqs, nil
}

func (l *driverLog) Renew(ctx context.Context, held ...sessionlog.Held) ([]uuid.UUID, error) {
	if err := l.s.enter(); err != nil {
		return nil, err
	}
	return l.Log.Renew(ctx, held...)
}

func (l *driverLog) Release(ctx context.Context, sid uuid.UUID, epoch int64) error {
	if err := l.s.enter(); err != nil {
		return err
	}
	return l.Log.Release(ctx, sid, epoch)
}

func (l *driverLog) AppendInput(ctx context.Context, sid uuid.UUID, actor event.Actor, in event.Event, opts sessionlog.AppendOpts) (int64, bool, error) {
	if err := l.s.enter(); err != nil {
		return 0, false, err
	}
	return l.Log.AppendInput(ctx, sid, actor, in, opts)
}

type driverExec struct{ s *simDriver }

func (e driverExec) Run(ctx context.Context, r execcmd.Run) error {
	if err := e.s.enter(); err != nil {
		return err
	}
	return e.s.w.m.serve(func(ex *executor.Executor) error {
		e.s.w.sentRun(r.Epoch, r.Call)
		return ex.Run(ctx, r)
	})
}

func (e driverExec) Kill(ctx context.Context, k execcmd.Kill) error {
	if err := e.s.enter(); err != nil {
		return err
	}
	return e.s.w.m.serve(func(ex *executor.Executor) error { return ex.Kill(ctx, k) })
}

func (e driverExec) Reconcile(ctx context.Context, r execcmd.Reconcile) (execcmd.Reconciliation, error) {
	if err := e.s.enter(); err != nil {
		return execcmd.Reconciliation{}, err
	}
	var rec execcmd.Reconciliation
	err := e.s.w.m.serve(func(ex *executor.Executor) error {
		var err error
		if rec, err = ex.Reconcile(ctx, r); err == nil {
			e.s.w.reconciled(r.Epoch, r.Calls)
		}
		return err
	})
	return rec, err
}

type stepRun struct {
	driver string
	start  core.State
	events []core.Event
}

type simWorld struct {
	t     *testing.T
	ctx   context.Context
	plan  plan
	db    *database
	tools *tools
	m     *machine
	front *front
	model *fakeModel
	sid   uuid.UUID
	agent []byte

	mu          sync.Mutex
	obs         *observed
	recons      []recon
	runs        []*stepRun
	current     map[string]*stepRun
	drivers     []*simDriver
	generation  int
	acquires    int
	faultDriver *simDriver
	fired       map[string]bool
	dupsInTurn  map[string]bool
}

type recon struct {
	epoch int64
	calls []string
}

func (w *simWorld) fire(fault string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.fired[fault] = true
}

func (w *simWorld) head(ctx context.Context) (int64, error) {
	var head int64
	err := w.db.pool.QueryRow(ctx, `select head_seq from sessions where id = $1`, w.sid).Scan(&head)
	return head, err
}

func (w *simWorld) acquired(s *simDriver, epoch int64) {
	head, err := w.head(context.Background())
	if err != nil {
		w.t.Errorf("read the log's head at an acquire: %v", err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.obs.acquired = append(w.obs.acquired, acquired{epoch: epoch, head: head})
	run := &stepRun{driver: s.name}
	w.runs = append(w.runs, run)
	w.current[s.name] = run
	w.acquires++
	if w.acquires == max(w.plan.faultAcquire, 1) {
		w.faultDriver = s
		s.killBefore.Store(int64(w.plan.killBefore))
		s.killAfter.Store(int64(w.plan.killAfter))
		s.pauseAt.Store(int64(w.plan.pauseAt))
		s.dropWrite.Store(int64(w.plan.dropWrite))
	}
}

func (w *simWorld) loadedAt(epoch int64, started []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.obs.loadStarted[epoch] = started
}

func (w *simWorld) sentRun(epoch int64, call string) {
	evs, err := w.db.events(w.ctx, w.sid)
	if err != nil {
		w.t.Errorf("read the log at a Run of %s: %v", call, err)
	}
	logged := slices.ContainsFunc(evs, func(ev event.Event) bool { return ev.Kind == event.KindToolStarted && callOf(ev) == call })
	w.mu.Lock()
	defer w.mu.Unlock()
	w.obs.runsSent = append(w.obs.runsSent, runSent{epoch: epoch, call: call, startedLogged: logged})
}

func (w *simWorld) stepped(s *simDriver, from core.State, e core.Event) {
	w.mu.Lock()
	defer w.mu.Unlock()
	run := w.current[s.name]
	if run == nil {
		return
	}
	if len(run.events) == 0 {
		run.start = from
	}
	run.events = append(run.events, e)
}

func (w *simWorld) holder(alive []*simDriver) *simDriver {
	var owner string
	var live bool
	err := w.db.pool.QueryRow(w.ctx, `select coalesce(lease_owner, ''), coalesce(lease_expires_at > clock_timestamp(), false)
		from sessions where id = $1`, w.sid).Scan(&owner, &live)
	if err != nil || !live {
		return nil
	}
	for _, s := range alive {
		if s.name == owner && !s.dead.Load() && !s.paused.Load() {
			return s
		}
	}
	return nil
}

func (w *simWorld) reconciled(epoch int64, calls []string) {
	head, err := w.head(w.ctx)
	if err != nil {
		w.t.Errorf("read the log's head at a Reconcile's answer: %v", err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.recons = append(w.recons, recon{epoch: epoch, calls: slices.Clone(calls)})
	if _, ok := w.obs.reconciledAt[epoch]; !ok {
		w.obs.reconciledAt[epoch] = head
	}
}

func (w *simWorld) marking(call string) {
	rec := w.m.record(w.sid, call)
	view := markView{rec: rec, alive: rec != nil && rec.Supervisor > 0 && procAlive(rec.Supervisor)}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.obs.marked[call] = view
}

func (w *simWorld) started(call string, epoch, seq int64) {
	evs, err := w.db.events(context.Background(), w.sid)
	if err != nil {
		w.t.Errorf("read the log at %s's tool_started: %v", call, err)
	}
	view := startView{epoch: epoch}
	for _, ev := range evs {
		if ev.Seq >= seq {
			break
		}
		if ev.Kind == event.KindToolResult && callOf(ev) == call {
			view.resultBefore = true
		}
		if (ev.Author == event.AuthorDriver || ev.Kind == event.KindToolStarted) && ev.Epoch > epoch {
			view.newerWrite = true
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, r := range w.recons {
		if r.epoch > epoch && slices.Contains(r.calls, call) {
			view.newerRecon = true
		}
	}
	w.obs.startedAt[call] = view
}

func (w *simWorld) dup(u string) {
	snap, err := w.db.log.Load(context.Background(), w.sid)
	if err != nil {
		w.t.Errorf("load the session at a repeat of %s: %v", u, err)
		return
	}
	if snap.Head.OpenTurn != 0 {
		w.mu.Lock()
		w.dupsInTurn[u] = true
		w.mu.Unlock()
	}
}

// EndProcesses is the stop's own call on the executor: it retires the instance, kills what the
// session left and answers each incarnation's outcome.
func (e driverExec) EndProcesses(ctx context.Context, r execcmd.EndProcesses) ([]execcmd.IncarnationOutcome, error) {
	if err := e.s.enter(); err != nil {
		return nil, err
	}
	var out []execcmd.IncarnationOutcome
	err := e.s.w.m.serve(func(ex *executor.Executor) error {
		var err error
		out, err = ex.EndProcesses(ctx, r)
		return err
	})
	return out, err
}

func (w *simWorld) startDriver() *simDriver {
	w.mu.Lock()
	w.generation++
	s := &simDriver{
		name: fmt.Sprintf("d%d", w.generation), w: w, clock: clocktest.New(time.Unix(1_800_000_000, 0)),
		done: make(chan struct{}), wake: make(chan struct{}),
	}
	w.drivers = append(w.drivers, s)
	w.mu.Unlock()
	d, err := driver.New(driver.Config{
		Log: &driverLog{Log: w.db.log, s: s}, Model: w.model.call, Owner: s.name, Clock: s.clock,
		Executor: func(_ context.Context, id string) (execcmd.Commander, error) {
			if id != "sim-executor" {
				return nil, sessionlog.ErrNoExecutor
			}
			return driverExec{s: s}, nil
		},
		Agents: func(name string) ([]byte, string, error) {
			if name != "sim" {
				return nil, "", fmt.Errorf("no agent %q", name)
			}
			return w.agent, "/sim/sim.md", nil
		},
		Deployment: agentdef.Deployment{Providers: map[string]agentdef.Provider{
			"fake": {API: agentloop.OpenAIResponses, BaseURL: "http://127.0.0.1:9", TokenFile: "/nonexistent"},
		}},
		ToolEnv: map[string]string{"PATH": "/usr/bin:/bin"},
		Renew:   simRenew, Stop: simStop,
		Stepped: func(_ uuid.UUID, from core.State, e core.Event) { w.stepped(s, from, e) },
		Logger:  testLogger(w.t),
	})
	if err != nil {
		w.t.Fatal(err)
	}
	s.d = d
	ctx, cancel := context.WithCancel(w.ctx)
	s.stop = cancel
	go func() {
		defer close(s.done)
		if err := d.Run(ctx); err != nil {
			w.t.Logf("driver %s: %v", s.name, err)
		}
	}()
	go func() {
		tick := time.NewTicker(simTick)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if !s.paused.Load() {
					s.clock.Advance(simTick)
				}
			}
		}
	}()
	return s
}

type planRun struct {
	runs        []*stepRun
	faultWrites int64
}

func runPlan(t *testing.T, db *database, p plan) planRun {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	w := &simWorld{
		t: t, ctx: ctx, plan: p, db: db, tools: newTools(t), obs: newObserved(),
		current: map[string]*stepRun{}, fired: map[string]bool{}, dupsInTurn: map[string]bool{},
	}
	parentage := watchParentage(t, w.tools.pids)
	deadline, _ := ctx.Deadline()
	budget := time.Until(deadline).Round(time.Millisecond)
	t.Logf("schedule %s: %s left in the test context at start", p.name, budget)
	w.agent = []byte("---\nname: sim\nmodel: [fake/m1]\n---\nYou run tools when asked.\n")
	xl := &execLog{log: db.exec, gate: newGate(), hold: func(string) bool { return false }, started: w.started,
		prestart: parentage.prestart}
	replay := &replayedReport{}
	if p.replayReport {
		xl.evidence = func(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, ev event.Event, seq int64) {
			if replay.resend(ctx, db.exec, sid, reporter, ev, seq) {
				w.fire("replayReport")
			}
		}
	}
	noStart := &heldConsume{nth: max(p.holdNth, 1), stop: "stop"}
	if len(p.resumeInputs) > 0 {
		noStart.stop = "stop2"
	}
	if p.holdConsume {
		xl.consume = func(ctx context.Context, sid uuid.UUID, f sessionlog.Forker) {
			// The reaper's own right is consumed with this process's tuple, the executor's; the call's
			// right carries the reaper's tuple. Only the call's consume is held.
			if f.PID == os.Getpid() {
				return
			}
			noStart.hold(ctx, w, sid)
		}
	}
	w.m = newMachine(t, xl, w.tools)
	gl := &gatewayLog{Log: db.log, gate: newGate(), hold: func(string) bool { return false }, dup: w.dup}
	w.front = newFront(t, w.ctx, gl, "sim-executor")
	w.model = &fakeModel{t: t, w: w, plan: p}
	w.sid = w.front.newSession(w.m.work)
	t.Cleanup(func() {
		for _, s := range w.drivers {
			s.kill()
			<-s.done
		}
	})

	var alive []*simDriver
	// A later input can background the tool and release the lease before the
	// start fault sees its holder. Queue the input batch first for these faults.
	batch := (p.killOnStart > 0 || p.pauseOnStart > 0) && len(p.inputs) > 1 && p.dupInTurn == ""
	if !batch {
		alive = []*simDriver{w.startDriver(), w.startDriver()}
	}
	acks := w.submitAll(gl)
	t.Cleanup(func() { <-acks.done })
	if batch {
		select {
		case <-acks.done:
			if lost := acks.failed(); len(lost) != 0 {
				t.Fatalf("inputs missing before the start fault: %v", lost)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		alive = []*simDriver{w.startDriver(), w.startDriver()}
	}
	var resumed *ackSet

	var spawned []spawnedProc
	var outside *outsideProc
	if p.spawn {
		outside = startOutside(t)
	}
	released := map[string]bool{}
	startedAt := map[string]time.Time{}
	poll := time.NewTicker(50 * time.Millisecond)
	defer poll.Stop()
	fired := func(f string) bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.fired[f]
	}
loop:
	for ctx.Err() == nil {
		tokens, err := w.tools.starts()
		if err != nil {
			t.Fatal(err)
		}
		for _, tok := range tokens {
			if _, ok := startedAt[tok]; !ok {
				startedAt[tok] = time.Now()
			}
			if !released[tok] && time.Since(startedAt[tok]) >= p.toolTime {
				released[tok] = true
				if err := w.tools.finish(tok); err != nil {
					t.Fatal(err)
				}
			}
		}
		n := len(tokens)
		if p.killOnStart > 0 && n >= p.killOnStart && !fired("killOnStart") {
			if s := w.holder(alive); s != nil {
				w.fire("killOnStart")
				s.kill()
			}
		}
		if p.pauseOnStart > 0 && n >= p.pauseOnStart && !fired("pauseOnStart") {
			if s := w.holder(alive); s != nil {
				w.fire("pauseOnStart")
				s.paused.Store(true)
			}
		}
		if p.restartAt > 0 && n >= p.restartAt && !fired("restartAt") {
			w.fire("restartAt")
			w.m.restart()
		}
		if p.loseAt > 0 && n >= p.loseAt && !fired("loseAt") {
			w.fire("loseAt")
			if p.killReaper {
				if err := killReapers(ctx, w.db, w.sid); err != nil {
					t.Fatal(err)
				}
			}
			w.m.lose()
			if s := w.holder(alive); s != nil {
				s.kill()
			}
		}
		if p.cancelAt > 0 && n >= p.cancelAt && !fired("cancelAt") {
			w.fire("cancelAt")
			if err := w.front.cancelTurn(w.sid); err != nil {
				t.Fatal(err)
			}
		}
		for i, s := range alive {
			if s.dead.Load() {
				<-s.done
				alive[i] = w.startDriver()
			} else if s.paused.Load() {
				epoch, _, err := w.db.lease(ctx, w.sid)
				if err != nil && ctx.Err() == nil {
					t.Fatalf("read lease while %s is paused: %v", s.name, err)
				}
				if err == nil && epoch > s.epoch.Load() {
					s.resume()
				}
			}
		}
		if w.settled(acks) && (resumed == nil || w.settled(resumed)) {
			if !p.stop {
				break
			}
			switch {
			case !fired("stop"):
				if p.spawn {
					spawned = observeSpawned(t, ctx, w.tools)
				}
				w.fire("stop")
				if _, err := w.front.stop(w.sid, "stop-"+p.name); err != nil {
					t.Fatalf("request the stop: %v", err)
				}
			case len(p.resumeInputs) == 0:
				if w.stopped(1) {
					break loop
				}
			case resumed == nil:
				// Fresh work on the same session, only once the first stop has completed.
				if w.stopped(1) {
					w.fire("resume")
					resumed = w.send(p.resumeInputs)
					t.Cleanup(func() { <-resumed.done })
				}
			case w.stopped(2):
				break loop
			}
		}
		select {
		case <-ctx.Done():
		case <-poll.C:
		}
	}

	readCtx := ctx
	if err := ctx.Err(); err != nil {
		t.Errorf("schedule %s did not settle: %v (%s left at start)", p.name, err, budget)
		cleanupCtx, stop := testwait.TeardownContext(t)
		defer stop()
		readCtx = cleanupCtx
	}
	evs, err := db.events(readCtx, w.sid)
	if err != nil {
		t.Fatal(err)
	}
	starts, err := w.tools.starts()
	if err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	w.obs.starts = starts
	maps.Copy(w.obs.acks, acks.got())
	if resumed != nil {
		maps.Copy(w.obs.acks, resumed.got())
	}
	w.obs.requests = w.model.seen()
	obs := w.obs
	out := planRun{runs: slices.Clone(w.runs)}
	if w.faultDriver != nil {
		out.faultWrites = w.faultDriver.writes.Load()
	}
	var unfired []string
	for _, f := range p.faults() {
		if !w.fired[f] {
			unfired = append(unfired, f)
		}
	}
	dupInTurn := w.dupsInTurn[p.dupInTurn]
	w.mu.Unlock()
	t.Logf("schedule %+v: %d events, %d tool starts, %d model calls, %d acquires, %d core runs, %d fault-holder writes",
		p, len(evs), len(obs.starts), len(obs.requests), len(obs.acquired), len(out.runs), out.faultWrites)
	if vs := checkTrace(evs, obs); len(vs) > 0 {
		t.Errorf("the trace breaks the model's properties:\n%s\nlog kinds %v", joinViolations(vs), kindsOf(evs))
	}
	checkLiveParentage(t, readCtx, db, w.sid, parentage, evs)
	if len(unfired) > 0 {
		t.Errorf("the schedule set faults that never fired: %v", unfired)
	}
	failedAcks := acks.failed()
	if resumed != nil {
		failedAcks = append(failedAcks, resumed.failed()...)
	}
	for _, u := range failedAcks {
		t.Errorf("delivery %s was never answered", u)
	}
	if p.dupInTurn != "" && !dupInTurn {
		t.Errorf("no repeat of %s reached the gateway while a turn was open", p.dupInTurn)
	}
	for _, want := range p.reach {
		kind, status, _ := strings.Cut(want, ":")
		if !slices.ContainsFunc(evs, func(ev event.Event) bool {
			if string(ev.Kind) != kind {
				return false
			}
			var b struct {
				Status string `json:"status"`
				Code   string `json:"code"`
			}
			_ = json.Unmarshal(ev.Body, &b)
			return status == "" || b.Status == status || b.Code == status
		}) {
			t.Errorf("the schedule did not reach its situation: no %s in the log, whose kinds are %v", want, kindsOf(evs))
		}
	}
	if p.stop {
		checkStop(t, readCtx, db, w.sid, p, evs, replay, noStart, spawned, outside)
	}
	if len(obs.acquired) < p.acquires {
		t.Errorf("the schedule took %d leases, want at least %d", len(obs.acquired), p.acquires)
	}
	return out
}

func sweep(t *testing.T, db *database) {
	total := 0
	for _, shape := range sweepShapes {
		total += 1 + 2*shape.writes
	}
	part, stride := schedulePart(t, total)
	offset := 0
	for _, shape := range sweepShapes {
		t.Run(shape.name, func(t *testing.T) {
			if offset%stride == part {
				if !t.Run("baseline", func(t *testing.T) {
					if got := runPlan(t, db, shape.plan).faultWrites; got != int64(shape.writes) {
						t.Fatalf("%s: the fault holder made %d fenced writes, want %d", shape.name, got, shape.writes)
					}
				}) {
					return
				}
			}
			for n := 1; n <= shape.writes; n++ {
				if (offset+2*n-1)%stride == part {
					p := shape.plan
					p.name, p.killBefore = fmt.Sprintf("%s-kill-before-%d", shape.name, n), n
					t.Run(p.name, func(t *testing.T) { runPlan(t, db, p) })
				}
				if (offset+2*n)%stride == part {
					p := shape.plan
					p.name, p.killAfter = fmt.Sprintf("%s-kill-after-%d", shape.name, n), n
					t.Run(p.name, func(t *testing.T) { runPlan(t, db, p) })
				}
			}
		})
		offset += 1 + 2*shape.writes
	}
}

type ackSet struct {
	mu   sync.Mutex
	seqs map[string]int64
	lost []string
	done chan struct{}
}

func (a *ackSet) got() map[string]int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return maps.Clone(a.seqs)
}

func (a *ackSet) failed() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.lost)
}

func (w *simWorld) submitAll(gl *gatewayLog) *ackSet {
	dropped := map[string]bool{}
	var dropMu sync.Mutex
	gl.after = func(u string) error {
		dropMu.Lock()
		defer dropMu.Unlock()
		if w.plan.dropAck[u] && !dropped[u] {
			dropped[u] = true
			w.fire("dropAck:" + u)
			return errLost
		}
		return nil
	}
	return w.send(w.plan.inputs)
}

// send delivers inputs in order through the client, recording each answer in its own ackSet.
func (w *simWorld) send(inputs []string) *ackSet {
	acks := &ackSet{seqs: map[string]int64{}, done: make(chan struct{})}
	go func() {
		defer close(acks.done)
		sent := map[string]bool{}
		for _, u := range inputs {
			if w.ctx.Err() != nil {
				return
			}
			if u == w.plan.dupInTurn && sent[u] {
				if err := within(w.ctx, "a turn to open before the repeat of "+u, func() bool {
					snap, err := w.db.log.Load(w.ctx, w.sid)
					return err == nil && snap.Head.OpenTurn != 0
				}); err != nil {
					if w.ctx.Err() != nil {
						return
					}
					w.t.Error(err)
				}
			}
			sent[u] = true
			answered := false
			for range 5 {
				got := <-w.front.submit(w.sid, u, "input "+u)
				if got.err == nil {
					acks.mu.Lock()
					acks.seqs[u] = got.res.Seq
					acks.mu.Unlock()
					answered = true
					break
				}
			}
			if !answered {
				acks.mu.Lock()
				acks.lost = append(acks.lost, u)
				acks.mu.Unlock()
			}
			select {
			case <-w.ctx.Done():
				return
			case <-time.After(30 * time.Millisecond):
			}
		}
	}()
	return acks
}

func (w *simWorld) settled(acks *ackSet) bool {
	select {
	case <-acks.done:
	default:
		return false
	}
	snap, err := w.db.log.Load(w.ctx, w.sid)
	if err != nil {
		return false
	}
	h := snap.Head
	if h.OpenTurn != 0 || len(h.PendingInputs) > 0 || len(h.OpenCalls) > 0 {
		return false
	}
	_, live, err := w.db.lease(w.ctx, w.sid)
	return err == nil && !live
}

func kindsOf(evs []event.Event) []string {
	out := make([]string, 0, len(evs))
	for _, ev := range evs {
		out = append(out, string(ev.Kind))
	}
	return out
}

func joinViolations(vs []violation) string {
	lines := make([]string, len(vs))
	for i, v := range vs {
		lines[i] = "  " + v.String()
	}
	return strings.Join(lines, "\n")
}
