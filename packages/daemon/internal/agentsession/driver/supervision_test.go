package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/clock/clocktest"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// acquireLog counts the Acquires a driver tries, by session, and closes listening once its Wake
// listens, after which no commit goes unseen.
type acquireLog struct {
	sessionlog.Log
	listening chan struct{}
	mu        sync.Mutex
	tried     map[uuid.UUID]int
}

func (l *acquireLog) AcquireLease(ctx context.Context, sid uuid.UUID, owner string, alone bool) (sessionlog.Taken, error) {
	l.mu.Lock()
	l.tried[sid]++
	l.mu.Unlock()
	return l.Log.AcquireLease(ctx, sid, owner, alone)
}

func (l *acquireLog) Wake(ctx context.Context) (<-chan sessionlog.Notice, error) {
	wakes, err := l.Log.Wake(ctx)
	close(l.listening)
	return wakes, err
}

func (l *acquireLog) tries(sid uuid.UUID) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.tried[sid]
}

// A commit to a session another driver holds starts no loop and no Acquire in this driver: the
// commit's notice names the live lease's owner, who serves it. A commit to a free session still
// does. Control: a driver that serves every notice tries, and fails, an Acquire of the held
// session for each of its commits.
func TestADriverLeavesASessionAnotherDriverHoldsToIt(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("coder", "You code.")
	holding := make(chan struct{})
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		if req.lastUser() == "hold" {
			close(holding)
			<-ctx.Done()
			return agentloop.CallResult{}, ctx.Err()
		}
		return say("done"), nil
	}
	r.start("a", nil)
	held := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(held, "hold", "hold")
	testwait.Receive(t, "driver a's model call", holding)
	log := &acquireLog{Log: r.log, listening: make(chan struct{}), tried: map[uuid.UUID]int{}}
	r.start("b", func(c *Config) { c.Log = log })
	testwait.Receive(t, "driver b to listen", log.listening)
	for i := range 5 {
		r.send(held, fmt.Sprintf("more-%d", i), "more")
	}
	free := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(free, "free", "answer")
	// Notices arrive in commit order, and a driver serves them one at a time.
	testwait.Eventually(t, "driver b to try the free session", func() bool { return log.tries(free) > 0 })
	if n := log.tries(held); n != 0 {
		t.Fatalf("driver b tried %d Acquires of the session driver a holds, want none", n)
	}
}

// A close that ends a turn while an input waits for the turn's next model call ends the session
// with that input still pending, as the log keeps it. No turn can take it any more, so the driver
// lets the session go: its loop ends and its lease is released. Control: a driver that counts the
// closed session's waiting input as work keeps the session and renews its lease until it stops.
func TestAClosedSessionWithAWaitingInputLetsItsLeaseGo(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("coder", "You code.")
	r.model.script = func(ctx context.Context, _ request) (agentloop.CallResult, error) {
		<-ctx.Done()
		return agentloop.CallResult{}, ctx.Err()
	}
	d, _ := r.start("driver", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	first := r.send(sid, "first", "think hard")
	testwait.Eventually(t, "the model call to start", func() bool { return len(r.model.seen()) == 1 })
	waiting := r.send(sid, "second", "and then this")
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, mustEvent(t, event.KindCloseRequested, event.AuthorGateway,
		event.CloseRequested{DeliveryID: "close-1", Reason: "the test closes it"}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	if b := decode[event.SessionEnded](t, r.await(sid, "the session to end", kind(event.KindSessionEnded))); b.Code != event.CodeClosed {
		t.Fatalf("the session ended %s, want closed", b.Code)
	}
	end := decode[event.TurnEnded](t, r.await(sid, "turn 1 to end", turnEnded(1)))
	if end.Code != event.CodeCancelled || len(end.InputSeqs) != 1 || end.InputSeqs[0] != first {
		t.Fatalf("turn 1 ended %+v, want cancelled listing input %d alone, with input %d left waiting", end, first, waiting)
	}
	testwait.Eventually(t, "the driver to let the closed session go", func() bool {
		return d.Held() == 0 && r.head(sid).LeaseOwner == ""
	})
}

// A compiled-in call that runs past its deadline is recorded as a timeout result, and its turn goes
// on to the next model call. Control: a driver that records every compiled-in result as ok or
// error by IsError stores an error result, and the test fails.
func TestACompiledInCallPastItsDeadlineIsATimeoutResult(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("coder", "You code.")
	const name = "hang"
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if len(req.results()) == 0 {
			return calls(toolCall{"h1", name, `{}`}), nil
		}
		return say("it timed out"), nil
	}
	r.start("driver", nil, WithTools(tools.Tool{
		Name: name, Description: "Hangs until its deadline.", Schema: json.RawMessage(`{"type":"object"}`),
		Placement: event.PlacementDriver, Deadline: 100 * time.Millisecond,
		Run: func(ctx context.Context, _ json.RawMessage) (event.CallToolResult, error) {
			<-ctx.Done()
			return event.CallToolResult{}, ctx.Err()
		},
	}))
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{name}})
	r.send(sid, "d1", "hang")
	if b := decode[event.TurnEnded](t, r.await(sid, "turn 1 to end", turnEnded(1))); b.Code != event.CodeDone {
		t.Fatalf("turn 1 ended %+v, want done after the timeout result", b)
	}
	res := decode[event.ToolResult](t, r.await(sid, "the call's result", kind(event.KindToolResult)))
	if res.Status != event.StatusTimeout || !res.Result.IsError || res.Refused {
		t.Fatalf("the hanging call's result is %+v, want a timeout", res)
	}
}

// A checkpoint that covers a call's reply and result lets the driver forget the call: its plan, its
// reply item and its executor. A call still open at the checkpoint is kept. Control: a driver that
// keeps every call it read for the lease holds c1 after the checkpoint that covered it.
func TestACheckpointLetsTheDriverForgetTheCallsItCovered(t *testing.T) {
	t.Parallel()
	d, err := unitDriver(Config{Log: renewLog{lease: sessionlog.DefaultLease}})
	if err != nil {
		t.Fatal(err)
	}
	s := &session{d: d, id: uuid.New(), lease: &lease{epoch: 1}, planned: map[core.CallID]event.ToolPlanned{},
		replyCalls: map[core.CallID]event.Item{}, startedOn: map[core.CallID]string{}, terminal: map[int64]core.Fault{}}
	s.apply(core.Opened{})
	feed := func(seq int64, k event.Kind, body any) {
		t.Helper()
		ev := mustEvent(t, k, event.AuthorDriver, body)
		ev.Seq, ev.Epoch = seq, 1
		if err := s.feed(ev, false, true); err != nil {
			t.Fatal(err)
		}
	}
	turn := func(from int64, turn int, id string) {
		args := json.RawMessage(`{"command":"true"}`)
		feed(from, event.KindInput, event.Input{DeliveryID: id, Source: event.SourceACP, Wake: true, Items: []event.Item{event.Text(event.RoleUser, "go")}})
		feed(from+1, event.KindTurnStarted, event.TurnStarted{Turn: turn, InputSeqs: []int64{from}})
		feed(from+2, event.KindModelReply, event.ModelReply{Turn: turn, Step: 1, Model: "m",
			Items: []event.Item{{Type: event.ItemFunctionCall, CallID: id, Name: "bash", Arguments: string(args)}}})
		feed(from+3, event.KindToolPlanned, event.ToolPlanned{Turn: turn, CallID: id, Name: "bash", Args: args, Placement: event.PlacementExecutor})
		feed(from+4, event.KindToolStarted, event.ToolStarted{CallID: id, ExecutorID: "x"})
	}
	kept := func() int { return len(s.planned) + len(s.replyCalls) + len(s.startedOn) }
	turn(1, 1, "c1")
	feed(6, event.KindToolResult, event.ToolResult{CallID: "c1", Status: event.StatusOK, Result: event.TextResult("ok", false)})
	feed(7, event.KindModelReply, event.ModelReply{Turn: 1, Step: 2, Model: "m"})
	feed(8, event.KindTurnEnded, event.TurnEnded{Turn: 1, Code: event.CodeDone, InputSeqs: []int64{1}})
	if kept() != 3 {
		t.Fatalf("before the checkpoint the driver keeps %v, %v, %v; want c1's", s.planned, s.replyCalls, s.startedOn)
	}
	feed(9, event.KindCheckpoint, event.Checkpoint{Method: event.MethodShake, CoversToSeq: 8, CoreState: core.EncodeState(s.state)})
	if kept() != 0 {
		t.Fatalf("after a checkpoint that covered c1 the driver keeps %v, %v, %v; want nothing", s.planned, s.replyCalls, s.startedOn)
	}
	turn(10, 2, "c2")
	feed(15, event.KindCheckpoint, event.Checkpoint{Method: event.MethodShake, CoversToSeq: 11, CoreState: core.EncodeState(s.state)})
	if kept() != 3 {
		t.Fatalf("after a checkpoint below the open c2 the driver keeps %v, %v, %v; want c2's", s.planned, s.replyCalls, s.startedOn)
	}
}

// renewLog is a log of which a driver needs only the lease's length and its renewals: each Renew
// sends what it was given on calls and answers renew's error, renewing every lease when nil.
type renewLog struct {
	sessionlog.Log
	lease time.Duration
	calls chan []sessionlog.Held
	err   error
}

func (l renewLog) Lease() time.Duration { return l.lease }

func (l renewLog) Renew(_ context.Context, held ...sessionlog.Held) ([]uuid.UUID, error) {
	l.calls <- held
	return nil, l.err
}

// awaitWake waits until the fake clock holds a timer due at at: the renewer's wait.
func awaitWake(t *testing.T, clk *clocktest.Fake, at time.Time) {
	t.Helper()
	testwait.Eventually(t, "the renewer to wait until "+at.Format(time.TimeOnly), func() bool {
		return slices.ContainsFunc(clk.Armed(), at.Equal)
	})
}

// unitDriver is a driver of cfg with the fields New requires that a unit test does not use.
func unitDriver(cfg Config) (*Driver, error) {
	cfg.Owner = "unit"
	cfg.Agents = func(string) ([]byte, string, error) { return nil, "", nil }
	cfg.Executor = func(context.Context, string) (executor.Commander, error) { return nil, sessionlog.ErrNoExecutor }
	return New(cfg)
}

// A driver renews every lease it holds in one Renew per interval, not one transaction per session.
// Control: a renewer that sends each lease in a Renew of its own makes three calls of one lease.
func TestADriverRenewsEveryLeaseInOneCall(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Now())
	log := renewLog{lease: 30 * time.Second, calls: make(chan []sessionlog.Held, 16)}
	d, err := unitDriver(Config{Log: log, Clock: clk, Renew: 5 * time.Second, Stop: 20 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	start := clk.Now()
	want := map[uuid.UUID]int64{}
	for epoch := range int64(3) {
		sid := uuid.New()
		want[sid] = epoch + 1
		defer d.hold(t.Context(), sid, sessionlog.Taken{Epoch: epoch + 1}, clk.Now(), noSlot).end()
	}
	for round := range 2 {
		awaitWake(t, clk, start.Add(time.Duration(round+1)*5*time.Second))
		clk.Advance(5 * time.Second)
		held := testwait.Receive(t, "a renewal", log.calls)
		got := map[uuid.UUID]int64{}
		for _, h := range held {
			got[h.Session] = h.Epoch
		}
		if !maps.Equal(got, want) {
			t.Fatalf("renewal %d carried %v, want every held lease %v in one call", round+1, held, want)
		}
		select {
		case more := <-log.calls:
			t.Fatalf("renewal %d made another call, of %v", round+1, more)
		default:
		}
	}
}

// A lease whose renewals keep failing is lost when Stop has passed since its last renewal, even
// when Stop falls between two renewals: the renewer wakes at that Stop. Control: a renewer that
// looks again only at its next interval loses the lease at 25 s, 3 s after its Stop of 22 s.
func TestALeaseIsLostAtItsStopBetweenRenewals(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Now())
	log := renewLog{lease: 30 * time.Second, calls: make(chan []sessionlog.Held, 16), err: errors.New("the database is out of reach")}
	d, err := unitDriver(Config{Log: log, Clock: clk, Renew: 5 * time.Second, Stop: 22 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	start := clk.Now()
	l := d.hold(t.Context(), uuid.New(), sessionlog.Taken{Epoch: 1}, clk.Now(), noSlot)
	defer l.end()
	for round := range 4 {
		awaitWake(t, clk, start.Add(time.Duration(round+1)*5*time.Second))
		clk.Advance(5 * time.Second)
		testwait.Receive(t, "a failed renewal", log.calls)
	}
	awaitWake(t, clk, start.Add(22*time.Second))
	if l.isLost() {
		t.Fatal("the lease was lost at 20 s, before its Stop of 22 s")
	}
	clk.Advance(2 * time.Second)
	testwait.Receive(t, "the lease to be lost at its Stop", l.lost)
}

// slowRenewLog is a renewLog whose first Renew answers only after the clock moved took: the
// database ran the renewal's statement at some time between its send and its answer. Later
// renewals wait for their deadline, so only the first one stamps the lease.
type slowRenewLog struct {
	renewLog
	clk  *clocktest.Fake
	took time.Duration
	once *sync.Once
}

func (l slowRenewLog) Renew(ctx context.Context, held ...sessionlog.Held) ([]uuid.UUID, error) {
	first := false
	l.once.Do(func() { first = true })
	if !first {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	l.clk.Advance(l.took)
	return l.renewLog.Renew(ctx, held...)
}

// A renewal whose answer is slow is counted from its send: the database ran its statement no
// earlier, so a Stop shorter than the lease still ends before the lease does. Control: a renewer
// that stamps a renewal when its answer comes counts the one sent at +5 s from +17 s, and the
// driver would act until +37 s under a lease that ends by +35 s.
func TestARenewalCountsFromItsSend(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Now())
	log := slowRenewLog{renewLog: renewLog{lease: 30 * time.Second, calls: make(chan []sessionlog.Held, 16)}, clk: clk, took: 12 * time.Second, once: &sync.Once{}}
	d, err := unitDriver(Config{Log: log, Clock: clk, Renew: 5 * time.Second, Stop: 20 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	start := clk.Now()
	l := d.hold(t.Context(), uuid.New(), sessionlog.Taken{Epoch: 1}, start, noSlot)
	defer l.end()
	awaitWake(t, clk, start.Add(5*time.Second))
	clk.Advance(5 * time.Second)
	testwait.Receive(t, "the renewal", log.calls)
	testwait.Receive(t, "the renewal to land", l.renewed)
	d.renewer.mu.Lock()
	last := l.last
	d.renewer.mu.Unlock()
	if !last.Equal(start.Add(5 * time.Second)) {
		t.Fatalf("the renewal sent at +5 s counts from +%s, want +5s", last.Sub(start))
	}
}

// slowAcquireLog is a renewLog whose AcquireLease answers only after the clock moved took, whose
// Load waits for its context, and whose Release does nothing.
type slowAcquireLog struct {
	renewLog
	clk  *clocktest.Fake
	took time.Duration
}

func (l slowAcquireLog) AcquireLease(context.Context, uuid.UUID, string, bool) (sessionlog.Taken, error) {
	l.clk.Advance(l.took)
	return sessionlog.Taken{Epoch: 1}, nil
}

func (l slowAcquireLog) Load(ctx context.Context, _ uuid.UUID) (sessionlog.Snapshot, error) {
	<-ctx.Done()
	return sessionlog.Snapshot{}, ctx.Err()
}

func (slowAcquireLog) Release(context.Context, uuid.UUID, int64) error { return nil }

// A lease whose Acquire answers slowly is counted from the Acquire's send, as a renewal is: the
// database ran the statement no earlier. Control: a driver that stamps the lease when Acquire
// answers counts it from +12 s.
func TestATakenLeaseCountsFromItsAcquire(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Now())
	log := slowAcquireLog{renewLog: renewLog{lease: 30 * time.Second}, clk: clk, took: 12 * time.Second}
	d, err := unitDriver(Config{Log: log, Clock: clk, Renew: 5 * time.Second, Stop: 20 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	start := clk.Now()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- d.runSession(ctx, uuid.New(), &entry{kick: make(chan struct{}, 1)}) }()
	var last time.Time
	testwait.Eventually(t, "the driver to hold the lease", func() bool {
		d.renewer.mu.Lock()
		defer d.renewer.mu.Unlock()
		for l := range d.renewer.held {
			last = l.last
		}
		return !last.IsZero()
	})
	cancel()
	testwait.Receive(t, "the session's loop to end", done)
	if !last.Equal(start) {
		t.Fatalf("the lease taken by an Acquire sent at +0 s counts from +%s, want +0s", last.Sub(start))
	}
}

// hungRenewLog is a renewLog whose Renew answers only when its context ends, as a database that
// stopped answering.
type hungRenewLog struct{ renewLog }

func (l hungRenewLog) Renew(ctx context.Context, held ...sessionlog.Held) ([]uuid.UUID, error) {
	l.calls <- held
	<-ctx.Done()
	return nil, ctx.Err()
}

// The end of a driver's last lease ends the renewal under way, so a renewal to a database that
// stopped answering keeps no Wait waiting. Control: a renewal bounded only by Stop keeps the
// renewer, and Wait, until the clock passes Stop, which this test's clock never does.
func TestEndingTheLastLeaseEndsItsRenewal(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Now())
	log := hungRenewLog{renewLog{lease: 30 * time.Second, calls: make(chan []sessionlog.Held, 16)}}
	d, err := unitDriver(Config{Log: log, Clock: clk, Renew: 5 * time.Second, Stop: 20 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	start := clk.Now()
	l := d.hold(t.Context(), uuid.New(), sessionlog.Taken{Epoch: 1}, start, noSlot)
	awaitWake(t, clk, start.Add(5*time.Second))
	clk.Advance(5 * time.Second)
	testwait.Receive(t, "the renewal", log.calls)
	l.end()
	waited := make(chan struct{})
	go func() {
		d.Wait()
		close(waited)
	}()
	testwait.Receive(t, "Wait to return once the driver's last lease ended", waited)
}

// New refuses a Stop at or past the log's lease: a driver that stops after its lease ran out
// would act under a lease another driver can take.
func TestNewRefusesAStopPastTheLease(t *testing.T) {
	t.Parallel()
	for _, stop := range []time.Duration{30 * time.Second, 40 * time.Second} {
		if _, err := unitDriver(Config{Log: renewLog{lease: 30 * time.Second}, Stop: stop}); err == nil ||
			!strings.Contains(err.Error(), "must be shorter than the log's lease") {
			t.Errorf("New with Stop %s and a 30 s lease answered %v, want a refusal", stop, err)
		}
	}
	if _, err := unitDriver(Config{Log: renewLog{lease: 30 * time.Second}, Stop: 29 * time.Second}); err != nil {
		t.Errorf("New with Stop 29 s and a 30 s lease: %v", err)
	}
}

// readLog records each Range a driver makes, and fails every Load while failLoad is set.
type readLog struct {
	sessionlog.Log
	failLoad atomic.Bool
	loads    atomic.Int32
	mu       sync.Mutex
	ranges   [][2]int64 // from, and the newest seq read (from-1 when none)
}

func (l *readLog) Load(ctx context.Context, sid uuid.UUID) (sessionlog.Snapshot, error) {
	l.loads.Add(1)
	if l.failLoad.Load() {
		return sessionlog.Snapshot{}, errors.New("the database is out of reach")
	}
	return l.Log.Load(ctx, sid)
}

func (l *readLog) Range(ctx context.Context, sid uuid.UUID, from, to int64) ([]event.Event, error) {
	evs, err := l.Log.Range(ctx, sid, from, to)
	newest := from - 1
	if len(evs) > 0 {
		newest = evs[len(evs)-1].Seq
	}
	l.mu.Lock()
	l.ranges = append(l.ranges, [2]int64{from, newest})
	l.mu.Unlock()
	return evs, err
}

func (l *readLog) reads() [][2]int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.ranges)
}

// A session whose resume failed before this lease wrote anything owes the live sink nothing, so
// the driver reads no log to flush. Control: a driver that flushes after every loop reads the
// session's whole log from seq 1.
func TestAFailedResumeReadsNoLogToFlush(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("coder", "You code.")
	log := &readLog{Log: r.log}
	log.failLoad.Store(true)
	d, _ := r.start("driver", func(c *Config) { c.Log = log })
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "d1", "hello")
	testwait.Eventually(t, "the resume to fail and the loop to end", func() bool { return log.loads.Load() > 0 && d.Held() == 0 })
	if reads := log.reads(); len(reads) != 0 {
		t.Fatalf("the driver read %v after a resume that wrote nothing failed, want no read", reads)
	}
}

// While a model call runs, each catch-up reads only the events after those an earlier one read,
// so a call that inputs keep arriving during reads each of them once. Control: a driver that reads
// from its last fed seq on every kick reads the first input again with each later one.
func TestAModelCallReadsEachArrivingEventOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("coder", "You code.")
	calling, release := make(chan struct{}), make(chan struct{})
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		if req.lastUser() == "hold" {
			close(calling)
			<-release
		}
		return say("done"), nil
	}
	log := &readLog{Log: r.log}
	r.start("driver", func(c *Config) { c.Log = log })
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "hold", "hold")
	testwait.Receive(t, "the model call", calling)
	before := len(log.reads())
	for i := range 3 {
		seq := r.send(sid, fmt.Sprintf("more-%d", i), "more")
		testwait.Eventually(t, "the driver to read the new input", func() bool {
			return slices.ContainsFunc(log.reads()[before:], func(rd [2]int64) bool { return rd[1] >= seq })
		})
	}
	during := log.reads()[before:]
	close(release)
	for i := 1; i < len(during); i++ {
		if during[i][0] <= during[i-1][1] {
			t.Fatalf("while the model call ran the driver read %v: a read began at or before seq %d, which an earlier one read", during, during[i-1][1])
		}
	}
	r.await(sid, "the turn to end", turnEnded(1))
}

// Notices of a session's own commits can reach the driver after its loop read them back, let the
// session go and left: they name nothing new, so they start no loop and no Acquire. A commit past
// what the loop fed still does. Control: a driver that serves every notice of a session it does
// not hold acquires the session again for its own turn_ended.
func TestLateNoticesOfASessionsOwnCommitsStartNoLoop(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.")
	r.model.script = func(context.Context, request) (agentloop.CallResult, error) { return say("done"), nil }
	wakes := make(chan sessionlog.Notice)
	log := &wakeTestLog{Log: r.log, wakes: wakes}
	d, _ := r.start("driver", func(c *Config) { c.Log = log })
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	wakes <- sessionlog.Notice{Session: sid, Seq: r.send(sid, "first", "go")}
	r.await(sid, "turn 1 to end", turnEnded(1))
	testwait.Eventually(t, "the driver to let the session go", func() bool { return d.Held() == 0 })
	head := r.head(sid).HeadSeq
	for seq := int64(2); seq <= head; seq++ {
		wakes <- sessionlog.Notice{Session: sid, Seq: seq, Owner: d.cfg.Owner}
	}
	// Run serves notices one at a time, so once this one is taken every earlier one was served.
	wakes <- sessionlog.Notice{Session: uuid.New(), Seq: 1, Owner: "another driver"}
	d.mu.Lock()
	_, serving := d.sessions[sid]
	d.mu.Unlock()
	if n := log.acquires.Load(); serving || n != 1 {
		t.Fatalf("after late notices of seqs 2 to %d the driver serves the session: %v, after %d Acquires; want no loop and one Acquire", head, serving, n)
	}
	wakes <- sessionlog.Notice{Session: sid, Seq: r.send(sid, "second", "again")}
	r.await(sid, "turn 2 to end", turnEnded(2))
	if n := log.acquires.Load(); n != 2 {
		t.Fatalf("the driver acquired %d times; want a second Acquire for the new input", n)
	}
}

// Folding a tool result into facts leaves every earlier facts value's changed files as they were,
// even two results folded into one earlier value, and lists a file once. Control: a fold that
// appends to the list in place gives the first branch the second branch's file.
func TestFactsKeepEarlierChangedFiles(t *testing.T) {
	t.Parallel()
	planned := map[core.CallID]event.ToolPlanned{}
	result := func(call, path string) event.Event {
		planned[core.CallID(call)] = event.ToolPlanned{CallID: call, Name: tools.Write, Args: json.RawMessage(`{"path":"` + path + `"}`)}
		return mustEvent(t, event.KindToolResult, event.AuthorDriver, event.ToolResult{CallID: call, Status: event.StatusOK, Result: event.TextResult("ok", false)})
	}
	var f facts
	for i, path := range []string{"a", "b", "c", "a"} {
		f = f.add(replayEvent{Event: result(fmt.Sprint("w", i), path)}, planned)
	}
	d := f.add(replayEvent{Event: result("d", "d")}, planned)
	e := f.add(replayEvent{Event: result("e", "e")}, planned)
	for _, c := range []struct {
		got  facts
		want []string
	}{{f, []string{"a", "b", "c"}}, {d, []string{"a", "b", "c", "d"}}, {e, []string{"a", "b", "c", "e"}}} {
		if !slices.Equal(c.got.totals.ChangedFiles, c.want) {
			t.Errorf("changed files %v, want %v", c.got.totals.ChangedFiles, c.want)
		}
	}
}
