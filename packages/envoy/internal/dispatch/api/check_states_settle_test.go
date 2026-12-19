// check_states_settle_test.go holds how a settle starts and runs (check_states.go): two writers
// and two settlers end with the state Dispatch computes; the loop settles at its start a mark
// written before it, and after its hub's next LISTEN a mark written while the hub had no
// connection; it rests with no timer while nothing is owed, and sets its timer to the due time of
// the earliest mark held for later, whichever process left it; a mark that falls due while a pass
// runs earns the next pass; a pass publishes, with no mark left, the state a release that withholds
// the event stored while it held the issue's lease; and a pass with no mark reads no CI record. The
// rig is check_states_test.go's.
package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// TestTwoWritersAndTheSettlerEndWithThePublishedStateDispatchComputes: two settlers, A and B, as
// two processes, each on a lease connection of its own. Writer 1 records a pass of k1 at H1 as the
// implementer, writer 2 retracts it, and the settles run in a fixed order, held at the settler's
// hooks. After each step the published state of k1 at H1 is the one a fresh compute gives and no
// mark of ACME-1 is left, and the events of k1 at H1 are yes, no, yes, no and no for fail. The
// hooks also count A's computes and read the marks each of A's rounds read (dueMarksOf, the read
// the round has just made, with nothing between): in step 2 A computes twice and publishes nothing
// while it is held; in step 4 one compute settles the marks of both writes; in step 5 writer 3's
// mark has the lower id, A's first round reads the mark of k2 alone and its second the mark of
// writer 3, which the first round left. Each of these is asserted after the step's stored-state
// comparison, so a fault that changes the step's events still fails at its events first. It fails
// at a settler that appends no check.state_changed.
func TestTwoWritersAndTheSettlerEndWithThePublishedStateDispatchComputes(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	a, b := rig.settler, rig.newSettler(t, "check states of a second process")
	settleOwedBy(t, rig.database, b)
	ctx := poolguard.WithTransactionTracking(t.Context())
	var k1 []checkStatesEvent
	// computes counts A's computes; read holds the ids of the marks each of A's rounds read. The
	// hooks run on A's goroutine, and the test reads both once A's settle has answered.
	var computes atomic.Int32
	var read [][]int64
	var readErr error
	readMarks := func(issue string) {
		marks, _, err := dueMarksOf(context.Background(), rig.database.Pool, issue)
		if err != nil && readErr == nil {
			readErr = err
		}
		slices.Sort(marks) // dueMarksOf aggregates in no order; the marks compared with are in id order
		read = append(read, marks)
	}

	// 1. B publishes the first state of k1 at H1.
	if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k1"); held {
		t.Fatalf("step 1: a state of k1 at H1 is published before #70 is at H1: %s/%s", row.state, row.reason)
	}
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantEvents(t, "step 1", eventsOfCheck(settleBy(t, rig, b), "k1", eachHeadH1), stateWant{"k1", eachHeadH1, "no", "no_result"})
	wantPublishedIsComputed(t, "step 1", rig, "k1", eachHeadH1)

	// 2. Writer 1 records; A computes yes and is held; writer 2 retracts; B skips, since A holds
	// the lease; A publishes yes, and its next round computes no and publishes it.
	pass := eachHeadResult(t, rig.handler, rig.issue, "k1", "implementer", "pass", eachHeadH1)
	hold := newHoldOnce(t)
	a.hooks.afterCompute = func(issue string) {
		computes.Add(1)
		hold.hook(issue)
	}
	after := lastEventID(t, rig.database)
	settled := make(chan [3]bool, 1)
	go func() {
		ran, failed, owed, _ := a.settle(ctx, rig.issue, true)
		settled <- [3]bool{ran, failed, owed}
	}()
	hold.await(t, "A's settle")
	if events := checkStateEventsAfter(t, rig.database, after); len(events) != 0 {
		t.Fatalf("step 2: A published %v while it was held after its compute, want nothing before its release", eventLines(events))
	}
	if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k1"); !held || row.state != "no" || row.reason != "no_result" {
		t.Fatalf("step 2: while A is held after its compute, the stored state of k1 at H1 is %s/%s (held %v), want no/no_result, step 1's", row.state, row.reason, held)
	}
	if retracted := retractAsPerson(t, rig.handler, pass, "Writer 2 retracts the pass."); retracted.Code != http.StatusCreated {
		t.Fatalf("writer 2's retraction: status=%d body=%s", retracted.Code, retracted.Body.String())
	}
	if ran, _, _, _ := b.settle(ctx, rig.issue, true); ran {
		t.Fatal("B settled ACME-1 while A held its lease")
	}
	hold.release()
	if outcome := <-settled; outcome != [3]bool{true, false, false} {
		t.Fatalf("A's settle answered ran, failed, owed = %v, want a settle that ran and left nothing", outcome)
	}
	a.hooks.afterCompute = nil
	// The retraction committed before A was released, so the yes A publishes first is the state A
	// computed before it was held, from writer 1's pass.
	step := eventsOfCheck(checkStateEventsAfter(t, rig.database, after), "k1", eachHeadH1)
	wantEvents(t, "step 2", step, stateWant{"k1", eachHeadH1, "yes", ""}, stateWant{"k1", eachHeadH1, "no", "no_result"})
	k1 = append(k1, step...)
	wantPublishedIsComputed(t, "step 2", rig, "k1", eachHeadH1)
	if n := computes.Load(); n != 2 {
		t.Fatalf("step 2: A computed %d times, want twice: yes before writer 2's retraction, and no after it", n)
	}

	// 3. Writer 1 records again and A settles it; writer 2 retracts and B settles it.
	pass = eachHeadResult(t, rig.handler, rig.issue, "k1", "implementer", "pass", eachHeadH1)
	step = eventsOfCheck(settleBy(t, rig, a), "k1", eachHeadH1)
	wantEvents(t, "step 3, A", step, stateWant{"k1", eachHeadH1, "yes", ""})
	k1 = append(k1, step...)
	if retracted := retractAsPerson(t, rig.handler, pass, "Writer 2 retracts the pass again."); retracted.Code != http.StatusCreated {
		t.Fatalf("writer 2's second retraction: status=%d body=%s", retracted.Code, retracted.Body.String())
	}
	step = eventsOfCheck(settleBy(t, rig, b), "k1", eachHeadH1)
	wantEvents(t, "step 3, B", step, stateWant{"k1", eachHeadH1, "no", "no_result"})
	k1 = append(k1, step...)
	wantPublishedIsComputed(t, "step 3", rig, "k1", eachHeadH1)

	// 4. Writers 1 and 2 record and retract before any settle: each write leaves its marks, and
	// one compute reads them all and publishes no event.
	pass = eachHeadResult(t, rig.handler, rig.issue, "k1", "implementer", "pass", eachHeadH1)
	recorded := marksHeld(t, rig.database, rig.issue)
	if retracted := retractAsPerson(t, rig.handler, pass, "Writer 2 retracts before a settle."); retracted.Code != http.StatusCreated {
		t.Fatalf("writer 2's third retraction: status=%d body=%s", retracted.Code, retracted.Body.String())
	}
	both := marksHeld(t, rig.database, rig.issue)
	if len(recorded) == 0 || len(both) <= len(recorded) {
		t.Fatalf("step 4: writer 1's record left %d marks of %s and writer 2's retraction %d more, want marks of each before a settle",
			len(recorded), rig.issue, len(both)-len(recorded))
	}
	computes.Store(0)
	read = nil
	a.hooks.afterMarks = readMarks
	a.hooks.afterCompute = func(string) { computes.Add(1) }
	if events := settleBy(t, rig, a); len(events) != 0 {
		t.Fatalf("step 4: a record and its retraction settled together published %v, want nothing", eventLines(events))
	}
	a.hooks.afterMarks, a.hooks.afterCompute = nil, nil
	wantPublishedIsComputed(t, "step 4", rig, "k1", eachHeadH1)
	if readErr != nil {
		t.Fatalf("step 4: read the marks A read: %v", readErr)
	}
	if n := computes.Load(); n != 1 || len(read) != 1 || !slices.Equal(read[0], markIDs(both)) {
		t.Fatalf("step 4: A computed %d times over rounds that read the marks %v, want one compute over the marks of both writes, %v", n, read, markIDs(both))
	}

	// 5. Writer 3's fail of k1, inserted in a transaction held open, draws the lower mark id; the
	// implementer's pass of k2 commits. A reads the mark of k2 alone, computes and is held while
	// writer 3 commits, publishes k2, and its next round reads the mark of writer 3, which the
	// first round left, and publishes k1, no for fail.
	writer3, err := rig.database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin writer 3: %v", err)
	}
	testcleanup.Add(t, func() { _ = writer3.Rollback(context.Background()) })
	writerFail(t, rig, func(ctx context.Context, sql string, args ...any) error {
		_, err := writer3.Exec(ctx, sql, args...)
		return err
	}, "k1", eachHeadH1)
	// Step 4 left no mark of ACME-1, so the marks writer 3's own transaction sees are its own.
	var writer3Marks []int64
	if err := writer3.QueryRow(context.Background(),
		`select coalesce(array_agg(id order by id), '{}') from check_states_owed where issue_key = $1`, rig.issue).Scan(&writer3Marks); err != nil {
		t.Fatalf("read writer 3's marks: %v", err)
	}
	eachHeadResult(t, rig.handler, rig.issue, "k2", "implementer", "pass", eachHeadH1)
	k2Marks := markIDs(marksHeld(t, rig.database, rig.issue))
	if len(writer3Marks) == 0 || len(k2Marks) == 0 || writer3Marks[len(writer3Marks)-1] >= k2Marks[0] {
		t.Fatalf("step 5: writer 3's marks are %v and the marks of k2's pass %v, want marks of each, writer 3's of the lower ids", writer3Marks, k2Marks)
	}
	computes.Store(0)
	read = nil
	hold = newHoldOnce(t)
	a.hooks.afterMarks = readMarks
	a.hooks.afterCompute = func(issue string) {
		computes.Add(1)
		hold.hook(issue)
	}
	after = lastEventID(t, rig.database)
	go func() {
		ran, failed, owed, _ := a.settle(ctx, rig.issue, true)
		settled <- [3]bool{ran, failed, owed}
	}()
	hold.await(t, "A's settle of k2")
	if events := checkStateEventsAfter(t, rig.database, after); len(events) != 0 {
		t.Fatalf("step 5: A published %v while it was held after its compute, want nothing before its release", eventLines(events))
	}
	if err := writer3.Commit(context.Background()); err != nil {
		t.Fatalf("commit writer 3: %v", err)
	}
	hold.release()
	if outcome := <-settled; outcome != [3]bool{true, false, false} {
		t.Fatalf("A's settle in step 5 answered ran, failed, owed = %v, want a settle that ran and left nothing", outcome)
	}
	a.hooks.afterMarks, a.hooks.afterCompute = nil, nil
	events := checkStateEventsAfter(t, rig.database, after)
	wantEvents(t, "step 5", events, stateWant{"k2", eachHeadH1, "yes", ""}, stateWant{"k1", eachHeadH1, "no", "fail"})
	k1 = append(k1, eventsOfCheck(events, "k1", eachHeadH1)...)
	wantPublishedIsComputed(t, "step 5", rig, "k1", eachHeadH1)
	if readErr != nil {
		t.Fatalf("step 5: read the marks A read: %v", readErr)
	}
	if len(read) != 2 || !slices.Equal(read[0], k2Marks) || !slices.Equal(read[1], writer3Marks) {
		t.Fatalf("step 5: A's rounds read the marks %v, want the marks of k2 alone, %v, then writer 3's, %v, which the first round left", read, k2Marks, writer3Marks)
	}
	if n := computes.Load(); n != 2 {
		t.Fatalf("step 5: A computed %d times, want twice: k2's change, then writer 3's", n)
	}

	wantEvents(t, "the events of k1 at H1 after step 1", k1,
		stateWant{"k1", eachHeadH1, "yes", ""}, stateWant{"k1", eachHeadH1, "no", "no_result"},
		stateWant{"k1", eachHeadH1, "yes", ""}, stateWant{"k1", eachHeadH1, "no", "no_result"},
		stateWant{"k1", eachHeadH1, "no", "fail"})
}

// loopReport is one wait a settler's loop reported (duty.WokenLoop.Waiting): the moment its one
// timer is armed for, with armed true; or a rest, armed false, in which it holds no timer and runs
// no pass until a wake. made is when the loop reported it.
type loopReport struct {
	at, made time.Time
	armed    bool
}

// loopWaits is every wait a settler's loop reported, in order, and how many.
type loopWaits struct {
	reports testwait.Stream[loopReport]
	count   atomic.Int64
}

// anyLoopReport matches every report, for a Next that reads the reports one by one.
func anyLoopReport(loopReport) bool { return true }

// runServedCheckStatesLoop runs the loop of the rig's settler server as a serving process runs it
// (Background.RunCheckStates, on checkStatesProduction), on wake and a lease connection of its own,
// until the test ends, and answers the waits it reports.
func runServedCheckStatesLoop(t *testing.T, rig *checkStatesRig, wake <-chan struct{}) *loopWaits {
	t.Helper()
	if rig.served.checkStatesSchedule != checkStatesProduction {
		t.Fatalf("the server runs the schedule %+v, want production's %+v", rig.served.checkStatesSchedule, checkStatesProduction)
	}
	waits := &loopWaits{}
	rig.served.checkStatesHooks.waiting = func(at time.Time, armed bool) {
		waits.count.Add(1)
		waits.reports.Add(loopReport{at: at, made: time.Now(), armed: armed})
	}
	leases, err := rig.callers.For("check states loop")
	if err != nil {
		t.Fatalf("reserve the loop's lease connection: %v", err)
	}
	background := rig.served.background()
	runCheckStatesLoop(t, func(ctx context.Context, wake <-chan struct{}) { background.RunCheckStates(ctx, leases, wake) }, wake)
	return waits
}

// checkStatesHub is a process's shared LISTEN connection (pglisten.Hub) on database, as
// cmd/dispatch runs it (startup_wakes.go), with one wake, on CheckStatesOwedChannel, which the hub
// signals on each notification there and after each LISTEN that succeeds. Every dial after the
// first waits until reconnect lets it, so a test holds the hub with no connection, and so with no
// LISTEN, for as long as it needs.
type checkStatesHub struct {
	wake                    <-chan struct{}
	connected, disconnected chan struct{}
	gate                    chan struct{}
	pid                     atomic.Uint32
}

// startCheckStatesHub starts a checkStatesHub on database until the test ends, and returns once
// its first LISTEN has succeeded and the hub has signalled the wake for it.
func startCheckStatesHub(t *testing.T, database *store.Store) *checkStatesHub {
	t.Helper()
	h := &checkStatesHub{connected: make(chan struct{}, 8), disconnected: make(chan struct{}, 8), gate: make(chan struct{})}
	dials := 0 // Only the hub's goroutine dials.
	hub := &pglisten.Hub{Owner: "check states test", Dial: func(ctx context.Context) (*pgx.Conn, error) {
		dials++
		if dials > 1 {
			select {
			case <-h.gate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		conn, err := database.Pool.Listener(ctx)
		if err == nil {
			h.pid.Store(conn.PgConn().PID())
		}
		return conn, err
	}}
	h.wake = hub.Wake(CheckStatesOwedChannel)
	hub.OnConnected(func() { h.connected <- struct{}{} })
	hub.OnDisconnected(func() { h.disconnected <- struct{}{} })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); hub.Run(ctx) }()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the check states hub to stop", done)
	})
	testwait.Receive(t, "the hub's first LISTEN", h.connected)
	// The hub signals its wakes on its own goroutine just after the LISTEN's callbacks, and
	// nothing reads this wake yet.
	testwait.Until(t, "the hub's signal after its first LISTEN", func() (int, bool) { return len(h.wake), len(h.wake) == 1 })
	return h
}

// disconnect ends the backend of the hub's connection and returns once the hub has closed that
// connection (OnDisconnected), after which no notification reaches it and its next dial waits for
// reconnect.
func (h *checkStatesHub) disconnect(t *testing.T, database *store.Store) {
	t.Helper()
	pid := h.pid.Load()
	var ended bool
	if err := database.Pool.QueryRow(testwait.Context(t), `select pg_terminate_backend($1)`, int32(pid)).Scan(&ended); err != nil || !ended {
		t.Fatalf("end the backend of the hub's connection, pid %d: ended %t, %v", pid, ended, err)
	}
	testwait.Receive(t, "the hub to close its connection", h.disconnected)
}

// reconnect lets the hub's waiting dial through and returns once its LISTEN on the new connection
// has succeeded.
func (h *checkStatesHub) reconnect(t *testing.T) {
	t.Helper()
	close(h.gate)
	testwait.Receive(t, "the hub's LISTEN on its new connection", h.connected)
}

// startIdleHubbedLoop runs the loop of the rig's settler server, woken by a checkStatesHub of its
// own, and returns once the loop rests: the hub's first LISTEN has signalled the wake before the
// loop starts, so the loop reports its attempt at start, then the attempt that signal earned
// (duty.RunWoken), and then, with nothing owed and no mark held for later, a rest with no timer.
func startIdleHubbedLoop(t *testing.T, rig *checkStatesRig) (*checkStatesHub, *loopWaits) {
	t.Helper()
	hub := startCheckStatesHub(t, rig.database)
	loop := runServedCheckStatesLoop(t, rig, hub.wake)
	for _, what := range []string{"the loop's attempt at start", "the loop's attempt the first LISTEN's signal earned"} {
		if attempt := testwait.Next(t, what, &loop.reports, anyLoopReport); !attempt.armed {
			t.Fatalf("%s is a rest, want an armed attempt", what)
		}
	}
	if rest := testwait.Next(t, "the loop's wait once those passes ended", &loop.reports, anyLoopReport); rest.armed {
		t.Fatalf("with nothing owed and no mark held for later, the loop armed its timer for %s on, want no timer", rest.at.Sub(rest.made))
	}
	return hub, loop
}

// TestAMarkWrittenBeforeTheSettlerStartsIsSettledByItsPassAtStart: the loop runs as the server
// runs it (Background.RunCheckStates), on the production schedule, with a wake that nothing
// signals, and starts after the tester's fail of k1 at H1, as a process starts after another
// stopped with a mark owed, or before its hub listens. Its first report is its attempt at start;
// that pass publishes k1 at H1, no for fail, and leaves no mark; and the loop then rests with no
// timer, since nothing is owed and no mark is held for later. It fails at a loop that, idle, arms
// its timer a second on, a period. Without duty.RunWoken's pass at start, the loop's first
// report is a rest, and the mark stays owed.
func TestAMarkWrittenBeforeTheSettlerStartsIsSettledByItsPassAtStart(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	settleOwed(t, rig)
	after := lastEventID(t, rig.database)
	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "fail", eachHeadH1)
	loop := runServedCheckStatesLoop(t, rig, make(chan struct{}))
	if start := testwait.Next(t, "the loop's attempt at start", &loop.reports, anyLoopReport); !start.armed {
		t.Fatalf("the loop's first report is a rest: it ran no pass at its start, so the mark written before it stays owed (%d marks of %s)",
			marksOf(t, rig.database, rig.issue), rig.issue)
	}
	if rest := testwait.Next(t, "the loop's wait after its pass at start", &loop.reports, anyLoopReport); rest.armed {
		t.Fatalf("after its pass at start the loop armed its timer for %s on, want no timer: nothing is owed and no mark is held for later", rest.at.Sub(rest.made))
	}
	wantEvents(t, "the pass at start", checkStateEventsAfter(t, rig.database, after), stateWant{"k1", eachHeadH1, "no", "fail"})
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Fatalf("the pass at start left %d marks of %s", left, rig.issue)
	}
}

// TestAMarkWrittenWhileTheHubHasNoConnectionIsSettledByThePassAfterItsNextLISTEN: the loop runs as
// the server runs it, on the production schedule, woken by a hub of its own as cmd/dispatch wakes
// it, and rests with no timer once its passes at start and on the first LISTEN have ended. The
// hub's connection is then ended, and while the hub has none the tester records a fail of k1 at
// H1: its mark is due, its notification reaches no process, and the loop reports nothing, so it
// runs no pass. Once the hub listens on a new connection, the loop runs one pass and rests again;
// that pass has published k1 at H1, no for fail, and left no mark, with no other write. It fails
// at a loop that, idle, arms its timer a second on, a period. Without the hub's signal after a
// LISTEN on a new connection (pglisten.Hub's onConnected), and with no periodic pass, the loop
// runs no pass after the reconnect and the mark stays owed.
func TestAMarkWrittenWhileTheHubHasNoConnectionIsSettledByThePassAfterItsNextLISTEN(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	settleOwed(t, rig)
	hub, loop := startIdleHubbedLoop(t, rig)

	hub.disconnect(t, rig.database)
	reported := loop.count.Load()
	after := lastEventID(t, rig.database)
	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "fail", eachHeadH1)
	if due := dueMarksHeld(t, rig.database, rig.issue); due == 0 {
		t.Fatalf("the tester's fail left no due mark of %s", rig.issue)
	}
	if more := loop.count.Load() - reported; more != 0 {
		t.Fatalf("the loop reported %d waits while the hub had no connection, want none: no wake and no timer may start a pass", more)
	}

	hub.reconnect(t)
	testwait.Next(t, "the loop to rest after the pass the hub's new LISTEN earned", &loop.reports, func(report loopReport) bool { return !report.armed })
	wantEvents(t, "the pass after the new LISTEN", checkStateEventsAfter(t, rig.database, after), stateWant{"k1", eachHeadH1, "no", "fail"})
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Fatalf("the pass after the new LISTEN left %d marks of %s", left, rig.issue)
	}
}

// TestTheSettlersTimerIsSetToTheDueTimeOfTheEarliestMarkHeldForLater: the loop runs as the server
// runs it, woken by a hub of its own, and rests with no timer. (a) In a process that runs no CI
// reconcile pass, a write marks the issue once a webhook's success of k3's job is in the CI record
// of H1: the loop's settle publishes k3 yes and leaves one mark due a second after the record
// leaves the bucket, an hour on (recordCIExpiry), and the loop arms its timer for that mark's due
// time, not a period on. (b) A mark due 5 minutes on is inserted as another process's settle
// leaves one, the release before this one's included: its insert notifies
// (check_states_owed_notify_later), so the resting loop wakes and arms its timer for that due time.
// (c) With its timer armed for a mark due 10 minutes on, the loop is woken by a mark due 5
// minutes on and moves its timer earlier, to the new mark's due time: the earliest of the marks
// held, read while a later timer stands. Each fails at a loop that, idle, arms its timer a second
// on, a period; without the migration's trigger, and with no periodic pass, (b)'s and
// (c)'s loops never wake; with the latest due time read in place of the earliest, (c)'s loop
// keeps its timer for the later mark.
func TestTheSettlersTimerIsSetToTheDueTimeOfTheEarliestMarkHeldForLater(t *testing.T) {
	t.Parallel()
	// deadline waits for the loop's first armed report that waits longer than the least gap, which
	// no attempt a wake earns does (its moment is the last pass's start and the gap), and fails the
	// test unless that wait is the one the mark's due time makes. The pass that armed it read the
	// next due time (nextDue) on the database's clock after processBefore and dbBefore, and the
	// loop reported it after that read; its timer is the process's clock then and the due time
	// less the database's clock then. So the wait it reported is at most due less dbBefore, and at
	// least due less the database's clock after the report, less the process's time from
	// processBefore to the report: bounds that compare each clock with itself, so no offset
	// between the two decides them.
	deadline := func(t *testing.T, rig *checkStatesRig, loop *loopWaits, what string, due, processBefore, dbBefore time.Time) {
		t.Helper()
		armed := testwait.Next(t, what, &loop.reports, func(report loopReport) bool {
			return report.armed && report.at.Sub(report.made) > checkStatesProduction.minGap
		})
		dbAfter := databaseNow(t, rig.database.Pool)
		wait, most, least := armed.at.Sub(armed.made), due.Sub(dbBefore), due.Sub(dbAfter)-armed.made.Sub(processBefore)
		if wait > most+time.Millisecond || wait < least-time.Millisecond {
			t.Fatalf("%s: the loop armed its timer %s on, want the wait to the mark's due time %s: between %s and %s", what, wait, due, least, most)
		}
	}
	t.Run("a mark its own settle left", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{currentHeadExpiry: true})
		owner, name, _ := strings.Cut(ciJobRepository, "/")
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		settleOwed(t, rig)
		if held := marksOf(t, rig.database, rig.issue); held != 0 {
			t.Fatalf("the settle of #70 at H1 with no CI record left %d marks of %s, want none", held, rig.issue)
		}
		_, loop := startIdleHubbedLoop(t, rig)
		rig.ci.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "completed", "success", time.Now().UTC().Format(time.RFC3339))
		after := lastEventID(t, rig.database)
		processBefore, dbBefore := time.Now(), databaseNow(t, rig.database.Pool)
		rig.owe(t, rig.issue)
		testwait.Until(t, "the loop's settle to publish k3 at H1 yes", func() ([]string, bool) {
			events := eventsOfCheck(checkStateEventsAfter(t, rig.database, after), "k3", eachHeadH1)
			return eventLines(events), len(events) == 1 && events[0].state() == "yes"
		})
		marks := marksHeld(t, rig.database, rig.issue)
		if len(marks) != 1 || marks[0].dueIn <= 2*checkStatesProduction.minGap {
			t.Fatalf("the marks of %s after the settle are %+v, want one, due when H1's record leaves the bucket", rig.issue, marks)
		}
		deadline(t, rig, loop, "the loop's timer after the settle that left the mark for the record's expiry", marks[0].dueAt, processBefore, dbBefore)
	})
	t.Run("a mark another process left", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesTwoChecks)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		settleOwed(t, rig)
		_, loop := startIdleHubbedLoop(t, rig)
		var due time.Time
		processBefore, dbBefore := time.Now(), databaseNow(t, rig.database.Pool)
		if err := rig.database.Pool.QueryRow(testwait.Context(t), `
			insert into check_states_owed (issue_key, due_at, failures) values ($1, now() + interval '5 minutes', 1)
			returning due_at`, rig.issue).Scan(&due); err != nil {
			t.Fatalf("leave a mark of %s due 5 minutes on: %v", rig.issue, err)
		}
		deadline(t, rig, loop, "the loop's timer after another process left a mark for later", due, processBefore, dbBefore)
	})
	t.Run("an earlier mark while a later one's timer stands", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesTwoChecks)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		settleOwed(t, rig)
		_, loop := startIdleHubbedLoop(t, rig)
		leave := func(what string, in time.Duration) time.Time {
			t.Helper()
			var due time.Time
			processBefore, dbBefore := time.Now(), databaseNow(t, rig.database.Pool)
			if err := rig.database.Pool.QueryRow(testwait.Context(t), `
				insert into check_states_owed (issue_key, due_at, failures) values ($1, now() + make_interval(secs => $2), 1)
				returning due_at`, rig.issue, in.Seconds()).Scan(&due); err != nil {
				t.Fatalf("leave a mark of %s due %s on: %v", rig.issue, in, err)
			}
			deadline(t, rig, loop, what, due, processBefore, dbBefore)
			return due
		}
		later := leave("the loop's timer for the mark due 10 minutes on", 10*time.Minute)
		earlier := leave("the loop's timer once a mark due 5 minutes on is left beside it", 5*time.Minute)
		if !earlier.Before(later) {
			t.Fatalf("the second mark is due at %s and the first at %s, want the second first", earlier, later)
		}
	})
}

// TestAMarkThatFallsDueWhileAPassRunsEarnsTheNextPass: a mark of a second issue held for an hour
// falls due while the pass settles the rig's issue, after the pass has read which issues hold a
// due mark: the hook moves its due time to the past with no insert, so nothing notifies, as the
// clock reaching a due time does. The pass answers a next pass no later than now, so the loop runs
// one after the least gap. It fails at a pass that reads the next due time of the marks not due
// yet alone and answers a pass a period on; with the read limited so and no period, the pass
// answers no next pass at all and the second issue's mark is never settled.
func TestAMarkThatFallsDueWhileAPassRunsEarnsTheNextPass(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	second := rig.fileIssue(t, "A second issue")
	settleOwed(t, rig)
	rig.exec(t, `insert into check_states_owed (issue_key, due_at) values ($1, now() + interval '1 hour')`, second)
	rig.owe(t, rig.issue)
	rig.settler.hooks.afterCompute = func(issue string) {
		if issue == rig.issue {
			rig.exec(t, `update check_states_owed set due_at = now() - interval '1 millisecond' where issue_key = $1`, second)
		}
	}
	next := rig.settler.pass(poolguard.WithTransactionTracking(t.Context()))
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Fatalf("the pass left %d marks of %s, want its settle to have deleted them", left, rig.issue)
	}
	if due := dueMarksHeld(t, rig.database, second); due != 1 {
		t.Fatalf("%s holds %d due marks after the pass, want the one that fell due while it ran", second, due)
	}
	if next.IsZero() || next.After(time.Now()) {
		t.Fatalf("the pass answers its next pass at %v, want no later than now: a mark of %s fell due while it ran", next, second)
	}
}

// TestAPassPublishesTheStateAWithholdingReleaseStoredWhileItHeldTheIssuesLease: a release that
// withholds check.state_changed settles beside this one during a rolling deploy. The tester's fail
// of k1 at H1 marks ACME-1 owed, and that release's settle takes ACME-1's lease first: while it
// holds the lease, it stores k1 at H1 no for fail naming no event (event_seq 0) and deletes the
// mark. A pass of this release's settler made then skips ACME-1, publishes nothing and answers its
// next pass no later than the least gap on. Once the lease is given back, that next pass, with no
// mark left, publishes k1 at H1 no for fail, once; k1's row names its event, the other rows keep
// theirs, and ACME-1 owes no mark. It fails at a settler that settles only the issues that hold a
// due mark: its next pass finds no issue, and the fail is never published.
func TestAPassPublishesTheStateAWithholdingReleaseStoredWhileItHeldTheIssuesLease(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	ctx := poolguard.WithTransactionTracking(t.Context())
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	settleOwed(t, rig)
	seqs := storedSeqs(t, rig, eachHeadH1)
	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "fail", eachHeadH1)
	if due := dueMarksHeld(t, rig.database, rig.issue); due == 0 {
		t.Fatalf("the tester's fail left no due mark of %s", rig.issue)
	}
	leases, err := rig.callers.For("a settle of a release that withholds the event")
	if err != nil {
		t.Fatalf("reserve the withholding settle's lease connection: %v", err)
	}
	after := lastEventID(t, rig.database)
	var next time.Time
	held := duty.Exclusive(ctx, nil, leases, checkStatesLeasePrefix+rig.issue, time.Time{}, 0, func(context.Context) {
		rig.exec(t, `update check_states set state = 'no', reason = 'fail', roles = '{tester}', event_seq = 0
			where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = 'k1'`, rig.issue, ciJobRepository, eachHeadH1)
		rig.exec(t, `delete from check_states_owed where issue_key = $1`, rig.issue)
		next = rig.settler.pass(ctx)
	})
	if !held {
		t.Fatalf("the withholding settle did not take the lease of %s", rig.issue)
	}
	if next.IsZero() || time.Until(next) > checkStatesTestSchedule.minGap {
		t.Fatalf("the pass made while another process held the lease of %s answers its next pass at %v, want no later than %s on", rig.issue, next, checkStatesTestSchedule.minGap)
	}
	if events := checkStateEventsAfter(t, rig.database, after); len(events) != 0 {
		t.Fatalf("the pass made while another process held the lease of %s published %v, want nothing", rig.issue, eventLines(events))
	}
	rig.settler.pass(ctx)
	published := checkStateEventsAfter(t, rig.database, after)
	wantEvents(t, "the pass after the lease was given back", published, stateWant{"k1", eachHeadH1, "no", "fail"})
	seqs["k1"] = published[0].Seq
	wantStoredSeqs(t, "after the pass", rig, eachHeadH1, seqs)
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Fatalf("the pass left %d marks of %s, want none", left, rig.issue)
	}
}

// countingCIRecords is the listener's CI record that counts each read of it.
type countingCIRecords struct {
	records interface {
		Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error)
	}
	reads atomic.Int32
}

func (c *countingCIRecords) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	c.reads.Add(1)
	return c.records.Head(ctx, owner, repo, number, sha)
}

// TestTheSettlerReadsNoCIRecordWithoutAMark: a settle of an issue whose head carries k3, a check CI
// proves, reads the head's record; then ten passes with no mark read none, so the settler polls
// no record. It fails at a settler that appends no check.state_changed.
func TestTheSettlerReadsNoCIRecordWithoutAMark(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	owner, name, _ := strings.Cut(ciJobRepository, "/")
	rig.ci.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "completed", "success", time.Now().UTC().Format(time.RFC3339))
	counting := &countingCIRecords{records: rig.ci.reader}
	rig.settler.ciRecords = counting
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantEventSet(t, "#70 at H1", settleOwed(t, rig),
		stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"}, stateWant{"k3", eachHeadH1, "yes", ""})
	if reads := counting.reads.Load(); reads == 0 {
		t.Fatal("the settle of #70 read no CI record, want the record of H1")
	}
	counting.reads.Store(0)
	ctx := poolguard.WithTransactionTracking(t.Context())
	for range 10 {
		rig.settler.pass(ctx)
	}
	if reads := counting.reads.Load(); reads != 0 {
		t.Fatalf("ten passes with no mark read %d CI records, want none", reads)
	}
}

// TestTwoProcessesContinueABacklogUnderTheIssuesLease: the bounded rounds of one issue's backlog
// run under its lease, one process at a time, and a round of either process goes on from the first
// head that still owes an event. ACME-1 has three heads of three checks and a bound of four events.
// Process A's first round holds the lease while process B tries to settle, and B does not run;
// then B publishes the second head and A the last, and the nine events are each head's three, in
// order, quiet, numbered on with no gap. B, which read the same backlog at its start, forgets it
// once a round finds nothing owed. It fails at a round that runs outside the lease or skips or
// repeats a head the other process published.
func TestTwoProcessesContinueABacklogUnderTheIssuesLease(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesThreeChecks)
	ctx := poolguard.WithTransactionTracking(t.Context())
	heads := backlogHeads(t, rig, 3)
	settleOwed(t, rig)
	a := startWithBacklog(t, rig, checkStatesTestSchedule, false)
	b := rig.newSettler(t, "a second backlog process")
	if err := b.readBacklog(ctx); err != nil {
		t.Fatalf("read the second process's backlog: %v", err)
	}
	hold := newHoldOnce(t)
	a.hooks.afterCompute = hold.hook
	after := lastEventID(t, rig.database)
	type outcome struct {
		ran, failed, owed bool
		appended          int
	}
	done := make(chan outcome, 1)
	go func() {
		ran, failed, owed, appended := a.settle(ctx, rig.issue, true)
		done <- outcome{ran, failed, owed, appended}
	}()
	hold.await(t, "the first backlog round")
	if ran, _, _, _ := b.settle(ctx, rig.issue, true); ran {
		t.Fatal("the second process settled the issue while its first round held the lease")
	}
	hold.release()
	if got := testwait.Receive(t, "the first backlog round", done); got != (outcome{true, false, true, 3}) {
		t.Fatalf("first backlog round = %+v, want ran, owed, and three events", got)
	}
	if ran, failed, owed, appended := b.settle(ctx, rig.issue, true); !ran || failed || !owed || appended != 3 {
		t.Fatalf("second process's continuation: ran=%t failed=%t owed=%t appended=%d, want true false true 3", ran, failed, owed, appended)
	}
	if ran, failed, owed, appended := a.settle(ctx, rig.issue, true); !ran || failed || owed || appended != 3 {
		t.Fatalf("first process's last round: ran=%t failed=%t owed=%t appended=%d, want true false false 3", ran, failed, owed, appended)
	}
	published := checkStateEventsAfter(t, rig.database, after)
	var want []stateWant
	for _, head := range heads {
		for _, check := range []string{"k1", "k2", "k3"} {
			want = append(want, stateWant{check, head, "no", "no_result"})
		}
	}
	wantEvents(t, "the alternating processes", published, want...)
	wantQuiet(t, "the alternating processes", published, slices.Repeat([]bool{true}, 9)...)
	for index, event := range published {
		if event.Payload.Serial != int64(10+index) {
			t.Fatalf("event %d has serial %d, want %d", index, event.Payload.Serial, 10+index)
		}
	}
	if _, err := b.settleRound(ctx, rig.issue, true); err != nil {
		t.Fatalf("observe the backlog completed by the other process: %v", err)
	}
	if b.backlog.holds(rig.issue) {
		t.Fatal("a process that observed the completed backlog still holds its rows")
	}
}

// TestADeletedBacklogIssueIsForgottenAfterItsMarksSettle: an issue deleted while its backlog drains
// takes its rows with it, and the next settle deletes the mark a write left of it and forgets it,
// so no pass returns to it. ACME-99's first round publishes one head's set of checks and leaves the
// others; a write marks it, and it is deleted. The next settle appends nothing, deletes the mark and
// leaves the backlog without ACME-99. It fails at a settle that keeps the mark or the backlog's
// hold of an issue that no longer exists.
func TestADeletedBacklogIssueIsForgottenAfterItsMarksSettle(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, "")
	ctx := poolguard.WithTransactionTracking(t.Context())
	rig.issue = "ACME-99"
	rig.exec(t, `insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'ACME', 99, 'The deleted backlog', '{"kind":"user","id":"alice"}', 'W')`, rig.issue)
	backlogHeads(t, rig, 3)
	settleOwed(t, rig)
	schedule := checkStatesTestSchedule
	schedule.backlogEvents = 1
	started := startWithBacklog(t, rig, schedule, false)
	if ran, failed, owed, _ := started.settle(ctx, rig.issue, true); !ran || failed || !owed {
		t.Fatalf("start the backlog: ran=%t failed=%t owed=%t, want true false true", ran, failed, owed)
	}
	rig.owe(t, rig.issue)
	rig.exec(t, `delete from events where issue_key = $1`, rig.issue)
	rig.exec(t, `delete from issues where key = $1`, rig.issue)
	if ran, failed, owed, appended := started.settle(ctx, rig.issue, true); !ran || failed || owed || appended != 0 {
		t.Fatalf("settle the deleted issue: ran=%t failed=%t owed=%t appended=%d, want true false false 0", ran, failed, owed, appended)
	}
	if started.backlog.holds(rig.issue) || marksOf(t, rig.database, rig.issue) != 0 {
		t.Fatal("the deleted issue still holds backlog rows or marks")
	}
}

// TestACancelledBacklogPassLeavesItsNextRoundForAnotherProcess: a pass cancelled inside a bounded
// round, after its compute and before its transaction, commits no part of it and leaves the heads
// it did not reach to whichever process settles next, which publishes them in order. Process A's
// pass publishes ACME-1's first head; its next pass is cancelled once its round has computed.
// Process B, started then, publishes the other two heads. It fails at a cancelled round that
// commits part of a head, and at one that leaves the issue unowed.
func TestACancelledBacklogPassLeavesItsNextRoundForAnotherProcess(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesThreeChecks)
	ctx, cancel := context.WithCancel(poolguard.WithTransactionTracking(t.Context()))
	defer cancel()
	heads := backlogHeads(t, rig, 3)
	settleOwed(t, rig)
	a := startWithBacklog(t, rig, checkStatesTestSchedule, false)
	after := lastEventID(t, rig.database)
	a.pass(ctx)
	computed := false
	a.hooks.afterCompute = func(string) {
		computed = true
		cancel()
	}
	a.pass(ctx)
	if !computed {
		t.Fatal("the second pass computed no round, want one cancelled after its compute")
	}
	first := checkStateEventsAfter(t, rig.database, after)
	if len(first) != 3 {
		t.Fatalf("the completed round and cancelled pass published %v, want the first head's three states", eventLines(first))
	}
	b := rig.newSettler(t, "the process continuing after cancellation")
	if err := b.readBacklog(poolguard.WithTransactionTracking(t.Context())); err != nil {
		t.Fatalf("read the remaining backlog: %v", err)
	}
	passUntilPublished(t, rig, b)
	published := checkStateEventsAfter(t, rig.database, after)
	var want []stateWant
	for _, head := range heads {
		for _, check := range []string{"k1", "k2", "k3"} {
			want = append(want, stateWant{check, head, "no", "no_result"})
		}
	}
	wantEvents(t, "the continuation after cancellation", published, want...)
}

// TestTheBacklogOutboxReadCountsOnlyDueEventsAndFailsClosed: the outbox bound counts the events the
// outbox has due to send, the ones never tried and the back-offs fallen due, and no back-off still
// to come and no pending command; a read that fails counts as owing more, and a process with no
// outbox owes nothing. It fails at a read that counts an event not due, or lets the backlog run when
// it cannot read the outbox.
func TestTheBacklogOutboxReadCountsOnlyDueEventsAndFailsClosed(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, "")
	ctx := t.Context()
	rig.exec(t, `update events set published_at = now()`)
	rig.exec(t, `
		insert into events (issue_key, seq, type, actor, payload, notify, next_attempt_at)
		select $1, 100000 + n, 'message.created', '{"kind":"user","id":"alice"}', payload, true, due
		from (values
			(1, '{}'::jsonb, null::timestamptz),
			(2, '{}'::jsonb, now() - interval '1 hour'),
			(3, '{}'::jsonb, now() + interval '1 hour'),
			(4, '{"pending":true}'::jsonb, null::timestamptz),
			(5, '{"pending":true}'::jsonb, now() - interval '1 hour')
		) as seeded(n, payload, due)`, rig.issue)
	started := rig.newSettler(t, "the paced backlog")
	started.outboxPublishes = true
	started.schedule.backlogOutboxDue = 1
	if !started.outboxOwesMore(ctx) {
		t.Fatal("two due events did not exceed a bound of one")
	}
	started.schedule.backlogOutboxDue = 2
	if started.outboxOwesMore(ctx) {
		t.Fatal("future back-offs or pending commands counted against the bound")
	}
	started.schedule.backlogOutboxDue = 1
	if err := rig.database.Pool.QueryRow(ctx, `select 1`).Scan(new(int)); err != nil {
		t.Fatalf("read through the pool before injecting its failure: %v", err)
	}
	started.pool = storetest.Traced(t, rig.database.Pool, nil, map[string]string{"search_path": "pg_catalog"})
	if !started.outboxOwesMore(ctx) {
		t.Fatal("an unreadable outbox admitted the backlog")
	}
	started.outboxPublishes = false
	if started.outboxOwesMore(ctx) {
		t.Fatal("a process with no outbox waited on its unreadable queue")
	}
}

// TestTheBacklogOutboxReadDoesNotWalkPublishedOrFutureEvents: the outbox bound's read walks the due
// events through the outbox's own partial indexes, no further than one past the bound, so a long
// log of sent events and back-offs still to come costs it nothing. A control with the indexes off
// reads more than 10,000 rows; the read itself reads 101 to 202, with the due events never tried
// and then backed off. It fails at a read that scans the event log.
func TestTheBacklogOutboxReadDoesNotWalkPublishedOrFutureEvents(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, "")
	ctx := t.Context()
	rig.exec(t, `update events set published_at = now()`)
	rig.exec(t, `
		insert into events (issue_key, seq, type, actor, payload, notify, published_at, next_attempt_at)
		select $1, 200000 + n, 'message.created', '{"kind":"user","id":"alice"}', '{}', true,
			case when n <= 10000 then now() else null end,
			case when n > 10000 then now() + interval '1 hour' else null end
		from generate_series(1, 20000) n`, rig.issue)
	rig.exec(t, `
		insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, 300000 + n, 'message.created', '{"kind":"user","id":"alice"}', '{}', true
		from generate_series(1, 101) n`, rig.issue)
	rig.exec(t, `analyze events`)
	recorder := &storetest.StatementRecorder{}
	started := rig.newSettler(t, "the outbox cost read")
	started.outboxPublishes = true
	started.schedule.backlogOutboxDue = 100
	started.pool = storetest.Traced(t, rig.database.Pool, recorder, nil)
	if !started.outboxOwesMore(ctx) {
		t.Fatal("101 fresh events did not exceed the bound of 100")
	}
	statements := recorder.Statements()
	if len(statements) != 1 {
		t.Fatalf("the outbox check sent %d statements, want its one queue read", len(statements))
	}
	statement := statements[0]
	rowsRead := func(plan analyzedNode) float64 {
		var read float64
		for _, node := range plan.everyNode() {
			if node.RelationName == "events" {
				read += (node.Rows + node.RemovedByFilter + node.RemovedByRecheck) * node.Loops
			}
		}
		return read
	}
	control := &store.Store{Pool: storetest.Traced(t, rig.database.Pool, nil, map[string]string{
		"enable_indexscan": "off", "enable_indexonlyscan": "off", "enable_bitmapscan": "off",
	})}
	blind, text := analyzePlan(t, control, statement, 101)
	if read := rowsRead(blind); read <= 10000 {
		t.Fatalf("the forced table-walk control read %.0f event rows, want more than 10000:\n%s", read, text)
	}
	for _, retry := range []bool{false, true} {
		if retry {
			rig.exec(t, `update events set next_attempt_at = now() - interval '1 hour' where issue_key = $1 and seq > 300000`, rig.issue)
			rig.exec(t, `analyze events`)
		}
		plan, text := analyzePlan(t, rig.database, statement, 101)
		if read := rowsRead(plan); read < 101 || read > 202 {
			t.Fatalf("outbox read with retry=%t read %.0f event rows, want 101 to 202 through the due indexes:\n%s", retry, read, text)
		}
	}
}
