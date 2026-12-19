// What a kept role's handover reports at its end (reportKeptRoleDrain), beside the handover rows of
// role_keep_handover_test.go, whose helpers it reuses.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// keptRoleDrainFailedLine is the one line a handover that failed writes at ERROR
// (reportKeptRoleDrain).
const keptRoleDrainFailedLine = "listener kept role drain failed"

// keptRoleShutdownLine is the line below ERROR a handover writes for a failure its NATS connection
// caused that still stood when the listener's shutdown ended the handover.
const keptRoleShutdownLine = "listener kept role drain stopped at the listener's shutdown on a failure of its NATS connection"

// laneReadLine names the failure of a pass's read of the role's kept lane (keptLaneHandover.retry),
// and walkLine the failure of a walk of that lane.
const (
	laneReadLine = "listener kept role message could not read the role's kept lane"
	walkLine     = "listener kept role drain could not walk the role's kept lane"
)

// connectionFailure reports whether a logged error is one the connection caused, read as the
// production check reads one: by the text of bus.ErrReconnecting or of
// bus.ErrRequestLostWithConnection. Which of the two a lost read is named depends on whether the
// client had finished its reconnect when the read returned.
func connectionFailure(message string) bool {
	return strings.Contains(message, bus.ErrReconnecting.Error()) || strings.Contains(message, bus.ErrRequestLostWithConnection.Error())
}

// reconnectingForward is a forward the bus refused because the connection was reconnecting, with
// the error the bus answers one with (bus.Reconnecting).
func reconnectingForward(int) error { return bus.Reconnecting(natsgo.ErrConnectionReconnecting) }

// disconnectedPublish is the error the bus gives a publish to subject that NATS disconnected during
// (bus's confirmedAcross).
func disconnectedPublish(subject string) error {
	return fmt.Errorf("bus: %w: NATS disconnected during the publish to %q", bus.ErrPublishUnconfirmed, subject)
}

// pausedForward is a forward stand-in whose first forward is made and then held: it says so on made
// and returns once the row lets it go, so the row can take the connection down before the walk
// confirms the copy it forwarded.
type pausedForward struct {
	made    chan struct{}
	proceed chan struct{}
	release sync.Once
}

func newPausedForward(t *testing.T) *pausedForward {
	f := &pausedForward{made: make(chan struct{}, 1), proceed: make(chan struct{})}
	t.Cleanup(f.letGo)
	return f
}

func (f *pausedForward) forward(attempt int) error {
	if attempt == 1 {
		f.made <- struct{}{}
		<-f.proceed
	}
	return nil
}

func (f *pausedForward) letGo() { f.release.Do(func() { close(f.proceed) }) }

// releaseSignalClock is a fake clock that says on released when a timeout it made after the row
// began watching (watch) is released: its maker releases one once the call it bounded has
// returned. A row that moves the clock past such a timeout waits on released to know that the call
// has returned before it changes what that call met. It also keeps the deadline of each Sleep in
// progress on it (sleeping), so a row can move the clock past a handover's pause and past no bound
// of a call (pausedUntil, awaitPastPauses).
type releaseSignalClock struct {
	*clocktest.Fake
	watching atomic.Bool
	released chan struct{}

	mu       sync.Mutex
	sleeping map[time.Time]int
}

func newReleaseSignalClock() *releaseSignalClock {
	return &releaseSignalClock{Fake: clocktest.New(time.Now()), released: make(chan struct{}, 1), sleeping: map[time.Time]int{}}
}

// Sleep is the fake's, with its deadline kept in sleeping while it waits. A handover's pause
// before its next pass (handOverKeptLanes) is a Sleep on this clock, and no bound of a read or a
// walk is: those are timeouts.
func (c *releaseSignalClock) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return c.Fake.Sleep(ctx, d)
	}
	at := c.Fake.Now().Add(d)
	c.mu.Lock()
	c.sleeping[at]++
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		if c.sleeping[at]--; c.sleeping[at] == 0 {
			delete(c.sleeping, at)
		}
		c.mu.Unlock()
	}()
	return c.Fake.Sleep(ctx, d)
}

// pausedUntil is the earliest deadline a Sleep on this clock waits for, before end, once that
// Sleep's timer is armed, and false while there is none: a move to it before then would land
// ahead of the timer, which would then be armed a whole pause past the move.
func (c *releaseSignalClock) pausedUntil(end time.Time) (time.Time, bool) {
	c.mu.Lock()
	var earliest time.Time
	for at := range c.sleeping {
		if at.Before(end) && (earliest.IsZero() || at.Before(earliest)) {
			earliest = at
		}
	}
	c.mu.Unlock()
	if earliest.IsZero() || !slices.ContainsFunc(c.Armed(), earliest.Equal) {
		return time.Time{}, false
	}
	return earliest, true
}

func (c *releaseSignalClock) watch() { c.watching.Store(true) }

func (c *releaseSignalClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	bounded, cancel := c.Fake.WithTimeout(ctx, d)
	if !c.watching.Load() {
		return bounded, cancel
	}
	return bounded, func() {
		cancel()
		select {
		case c.released <- struct{}{}:
		default:
		}
	}
}

// mendRelay has relay take connections again after cut, so the client's reconnect completes.
func mendRelay(relay *listenerRelay) { relay.severed.Store(false) }

// reportRig is one listener whose connection to its server runs through a relay
// (listenerRelay), so a row can have a request of a handover's lost with its connection, or hold
// the connection down. The handover's window, its pauses and its reads' bounds run on clock, which
// only the row moves; clk is its fake. forward stands in for the forward to the role's holder; one
// it fails is one the walk could not make.
type reportRig struct {
	harness listenerDeliveryHarness
	relay   *listenerRelay
	clock   *releaseSignalClock
	clk     *clocktest.Fake
	cfg     listenerDeliveryHandlerConfig
	role    string
	// kept is the copy the rig keeps on role's lane for the holder that claims the role.
	kept keptRoleCopy
	// forwards carries the dedupe key of each forward the stand-in made.
	forwards chan string
	// attempts counts the forwards the walks tried, the failed ones included.
	attempts atomic.Int32
}

func newReportRig(t *testing.T, role string, forward func(attempt int) error, options ...bus.ConnectOption) *reportRig {
	t.Helper()
	relay := startListenerRelay(t, testnats.URL(t))
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, relay.relayed, append([]bus.ConnectOption{bus.WithPromptReconnect()}, options...)...))
	clock := newReleaseSignalClock()
	rig := &reportRig{harness: harness, relay: relay, clock: clock, clk: clock.Fake, role: role, forwards: make(chan string, 4)}
	rig.cfg = harness.config
	rig.cfg.clock = clock
	rig.cfg.forwardRole = inlineForward(func(_ string, item contracts.Envelope, _ string, _ time.Duration) error {
		attempt := int(rig.attempts.Add(1))
		if forward != nil {
			if err := forward(attempt); err != nil {
				return err
			}
		}
		rig.forwards <- item.DedupeKey
		return nil
	})
	kept, err := keepRoleMessage(context.Background(), rig.cfg, role, listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-00"), bus.Keep{})
	if err != nil {
		t.Fatalf("keep the copy; the listener log says why:\n%s", harness.logs.String())
	}
	rig.kept = kept
	claimRoleWith(t, harness, "ses_"+role, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	return rig
}

// handoverStart is one start of a handover that hands a role's lanes over, with the listener's
// shutdown of the handover it started.
type handoverStart struct {
	name string
	// run starts the handover and returns the channel that closes once it has returned, its
	// report written, and the shutdown.
	run func(t *testing.T, r *reportRig) (ended <-chan struct{}, shutdown func())
}

// keepStart is the start a keep, a registration, the session relay, a takeover pass and the claim
// route's refresh of a claimant each make (runKeptRoleDrain), which the listener's shutdown ends
// through the guards it hands every such handover (roleKeepGuards.end).
var keepStart = handoverStart{name: "runKeptRoleDrain", run: func(_ *testing.T, r *reportRig) (<-chan struct{}, func()) {
	return r.startAsync(runKeptRoleDrain), r.cfg.roleKeepDrains.end
}}

// handoverStarts is every start of a handover that hands lanes over: keepStart, the claim route's
// for the role its claim took (runTakenRoleDrain), and the sweep's (handOverSweptRole), which runs
// under the sweep's loop context, the one the listener's stop cancels.
var handoverStarts = []handoverStart{
	keepStart,
	{name: "runTakenRoleDrain", run: func(_ *testing.T, r *reportRig) (<-chan struct{}, func()) {
		return r.startAsync(runTakenRoleDrain), r.cfg.roleKeepDrains.end
	}},
	{name: "handOverSweptRole", run: func(t *testing.T, r *reportRig) (<-chan struct{}, func()) {
		ctx, stop := context.WithCancel(context.Background())
		t.Cleanup(stop)
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			handOverSweptRole(ctx, r.cfg, r.role, nil, []keptLane{{role: r.role}}, func() {})
		}()
		return ended, stop
	}},
}

// startAsync starts run for the rig's role as the listener starts a handover in a goroutine of its
// own (startHandover), and returns the channel that closes once run has returned.
func (r *reportRig) startAsync(run func(context.Context, listenerDeliveryHandlerConfig, string)) <-chan struct{} {
	ended := make(chan struct{})
	startHandover(r.cfg, r.role, func(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) {
		defer close(ended)
		run(ctx, cfg, role)
	})
	return ended
}

// holdLaneRead has the relay hold the next read of the role's kept lane. Call it before the
// handover starts.
func (r *reportRig) holdLaneRead() {
	r.relay.arm(`"last_by_subj":"`+bus.KeptRoleSubject(r.role)+`"`, 1)
}

// awaitHeldLaneRead returns once the relay holds the read holdLaneRead named.
func (r *reportRig) awaitHeldLaneRead(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the relay to hold the handover's read of role "+r.role+"'s kept lane", r.relay.swallowed)
}

// loseHeldLaneRead has the read the relay holds lost with its connection: the relay drops every
// link, and the client reconnects through it, so the read returns at the reconnect.
func (r *reportRig) loseHeldLaneRead(t *testing.T) {
	t.Helper()
	r.awaitHeldLaneRead(t)
	r.relay.drop()
}

// takeDown refuses the client every connection to its server (listenerRelay.cut) and returns once
// the client has found its connection gone, so each call it makes waits for a connection that does
// not come back until the row mends the relay (mendRelay).
func (r *reportRig) takeDown(t *testing.T) {
	t.Helper()
	r.relay.cut()
	testwait.Eventually(t, "the client to find its connection to its server gone", func() bool {
		return r.harness.client.Connection().Status() == natsgo.RECONNECTING
	})
}

// pausedBeforeItEnded waits until the handover whose end ended says has returned, or has armed the
// first pause a failed pass earns (roleKeepDrainRetryPause), and reports whether it paused. No
// pause ends until the row moves the clock, and no read arms a bound of that length.
func (r *reportRig) pausedBeforeItEnded(t *testing.T, ended <-chan struct{}) bool {
	t.Helper()
	pause := r.clk.Now().Add(roleKeepDrainRetryPause)
	return testwait.Until(t, "the handover to end or to arm its pause before its next pass", func() (bool, bool) {
		select {
		case <-ended:
			return false, true
		default:
		}
		paused := slices.Contains(r.clk.Armed(), pause)
		return paused, paused
	})
}

// awaitPastPauses receives once from ch, as testwait.Receive does, and meanwhile moves the rig's
// clock to the end of each pause a handover sleeps in before its window ends
// (releaseSignalClock.pausedUntil), and past no bound of a read or a walk. The rig's clock moves
// only by the row, so a pass that failed before what the row waits for - a read of the lane, a
// resolution of the holder or a walk that did not answer, which a loaded machine makes now and
// then - pauses until the row moves it, and what the row waits for comes from the pass after that
// pause: waited for with the clock held, it never comes, and the row waits until the test
// binary's give-up (job 153462577272, handOverSweptRole/grant_refused, 26 minutes). A row that
// waits for a pause itself, or for the window's end, moves the clock itself instead.
func awaitPastPauses[T any](t *testing.T, r *reportRig, what string, ch <-chan T) T {
	t.Helper()
	end := r.clk.Now().Add(roleKeepHandoverWindow)
	return testwait.Until(t, what, func() (T, bool) {
		select {
		case value := <-ch:
			return value, true
		default:
		}
		if at, paused := r.clock.pausedUntil(end); paused {
			r.clk.Set(at)
		}
		var none T
		return none, false
	})
}

// moveCursorPastTheCopy writes the role's drain cursor past the rig's copy, as another listener's
// walk that forwarded it does.
func (r *reportRig) moveCursorPastTheCopy(t *testing.T) {
	t.Helper()
	r.writeCursor(t, func(bus.KeptRoleCursor) bus.KeptRoleCursor { return bus.KeptRoleCursor{Kept: r.kept.sequence} })
}

// leaveForwardClaim writes the role's drain cursor as a walk leaves it whose forward of the rig's
// copy failed while the stream may hold that forward (roleKeepLaneCursor.release): the next walk
// takes the copy over as one whose forward may have reached the holder.
func (r *reportRig) leaveForwardClaim(t *testing.T) {
	t.Helper()
	r.writeCursor(t, func(c bus.KeptRoleCursor) bus.KeptRoleCursor {
		return bus.KeptRoleCursor{Kept: c.Kept, ForwardUnconfirmed: r.kept.sequence}
	})
}

// writeCursor replaces the role's drain cursor with what next makes of the one the stream holds.
func (r *reportRig) writeCursor(t *testing.T, next func(bus.KeptRoleCursor) bus.KeptRoleCursor) {
	t.Helper()
	ctx := testwait.Context(t)
	stored, err := r.harness.client.ReadKeptRoleCursor(ctx, r.role)
	if err != nil {
		t.Fatalf("read role %s's drain cursor: %v", r.role, err)
	}
	cursor := next(stored.Cursor)
	body, err := json.Marshal(cursor)
	if err != nil {
		t.Fatalf("encode role %s's drain cursor: %v", r.role, err)
	}
	if _, err := r.harness.client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(r.role), body, stored.Sequence); err != nil {
		t.Fatalf("write role %s's drain cursor %+v: %v", r.role, cursor, err)
	}
}

// requireForwarded requires the one forward of the rig's copy, made before the handover returned.
func (r *reportRig) requireForwarded(t *testing.T) {
	t.Helper()
	want := roleForwardDedupePrefix + r.kept.item.DedupeKey
	select {
	case key := <-r.forwards:
		if key != want {
			t.Fatalf("the handover forwarded %s, want the copy %s", key, want)
		}
	default:
		t.Fatalf("the handover of role %s returned with its copy not forwarded:\n%s", r.role, r.harness.logs.String())
	}
}

// requireNoErrorLine fails the row, naming the line, where the listener logged one at ERROR.
func (r *reportRig) requireNoErrorLine(t *testing.T, what string) {
	t.Helper()
	if line := firstErrorLine(r.harness.logs.String()); line != "" {
		t.Fatalf("%s logged at ERROR: %s", what, line)
	}
}

// requireShutdownLine requires the one line keptRoleShutdownLine for the rig's role, at WARN,
// naming what failed and an error its connection caused.
func (r *reportRig) requireShutdownLine(t *testing.T, failed string) {
	t.Helper()
	logs := r.harness.logs.String()
	lines := linesIn(logs, keptRoleShutdownLine, map[string]any{"role": r.role})
	if len(lines) != 1 {
		t.Fatalf("the handover logged %d lines %q for role %s, want 1:\n%s", len(lines), keptRoleShutdownLine, r.role, logs)
	}
	assertRecordFields(t, lines[0], map[string]any{"level": "WARN", "failed": failed})
	if message, _ := lines[0]["error"].(string); !connectionFailure(message) {
		t.Fatalf("the line %q names the error %q, want one its connection caused", keptRoleShutdownLine, message)
	}
}

// reportedError is what a row requires of the one line keptRoleDrainFailedLine: its attributes,
// and whether its error is one the connection caused, or else a text it carries.
type reportedError struct {
	unconfirmed, windowEnded, discovery bool
	connection                          bool
	carries                             string
}

// requireErrorLine requires the one line keptRoleDrainFailedLine for the rig's role, at ERROR, as
// want says.
func (r *reportRig) requireErrorLine(t *testing.T, want reportedError) {
	t.Helper()
	logs := r.harness.logs.String()
	lines := linesIn(logs, keptRoleDrainFailedLine, map[string]any{"role": r.role})
	if len(lines) != 1 {
		t.Fatalf("the handover logged %d lines %q for role %s, want 1:\n%s", len(lines), keptRoleDrainFailedLine, r.role, logs)
	}
	assertRecordFields(t, lines[0], map[string]any{
		"level":        "ERROR",
		"unconfirmed":  want.unconfirmed,
		"window_ended": want.windowEnded,
		"discovery":    want.discovery,
	})
	if message, _ := lines[0]["error"].(string); want.connection && !connectionFailure(message) {
		t.Fatalf("the line %q names the error %q, want one its connection caused", keptRoleDrainFailedLine, message)
	}
	if want.carries != "" {
		assertRecordErrorCarries(t, lines[0], want.carries)
	}
}

// A read of a claimed role's kept lane whose connection lost it is waited out, and the pass after
// the pause reads the lane again and hands its copy over, so the failure of the read before it no
// longer stands and the handover reports nothing.
func TestAHandoverReadsALaneReadItsConnectionLostAgainAndLogsNoError(t *testing.T) {
	t.Parallel()
	rig := newReportRig(t, "kept-report-read-again", nil)
	rig.holdLaneRead()
	ended, _ := keepStart.run(t, rig)
	rig.loseHeldLaneRead(t)
	if !rig.pausedBeforeItEnded(t, ended) {
		t.Fatalf("the handover ended at the lane read its connection lost, reading the lane no more:\n%s", rig.harness.logs.String())
	}
	rig.clk.Advance(roleKeepDrainRetryPause)
	testwait.Receive(t, "the handover to end once it read the lane again", ended)

	rig.requireForwarded(t)
	rig.requireNoErrorLine(t, "the handover that read its lane again after a read its connection lost")
}

// A walk whose forward failed because the connection was reconnecting is waited out, and the pass
// after the pause reads the lane first. Another listener's walk can have forwarded the copy in that
// pause, and the pass then ends the handover with nothing left to do.
func TestAHandoverThatFindsTheLaneEmptyAfterAFailedWalkLogsNoError(t *testing.T) {
	t.Parallel()
	rig := newReportRig(t, "kept-report-recovered-walk", reconnectingForward)
	ended, _ := keepStart.run(t, rig)
	awaitHandoverPause(t, rig.clk, roleKeepDrainRetryPause)
	rig.moveCursorPastTheCopy(t)
	rig.clk.Advance(roleKeepDrainRetryPause)
	testwait.Receive(t, "the handover to end on a lane with nothing left", ended)

	if attempts := rig.attempts.Load(); attempts != 1 {
		t.Fatalf("the walks tried %d forwards, want the one that failed: the pass after it found nothing left", attempts)
	}
	rig.requireNoErrorLine(t, "the handover whose walk failed and whose next pass found nothing left")
}

// A read of a claimed role's kept lane whose connection lost it is waited out, and the failure
// carried out of the handover. The listener's shutdown ends its handovers, and for one ended in
// that pause nothing was lost: the lane is left to the next listener's claim and to the sweep, the
// hand-over a deploy relies on. It is written once below ERROR, naming the read, from every start
// that hands lanes over.
func TestAHandoverTheShutdownEndsAfterALostLaneReadLogsNoError(t *testing.T) {
	t.Parallel()
	for _, start := range handoverStarts {
		t.Run(start.name, func(t *testing.T) {
			t.Parallel()
			rig := newReportRig(t, "kept-report-shutdown-read", nil)
			rig.holdLaneRead()
			ended, shutdown := start.run(t, rig)
			rig.loseHeldLaneRead(t)
			awaitHandoverPause(t, rig.clk, roleKeepDrainRetryPause)
			shutdown()
			testwait.Receive(t, "the handover the listener's shutdown ended to return", ended)

			rig.requireNoErrorLine(t, "the handover the listener's shutdown ended in the pause after a read its connection lost")
			rig.requireShutdownLine(t, laneReadLine)
		})
	}
}

// detachedFlushClock is the window clock of a client whose confirming flushes, like production's
// (FlushTimeout), take no caller context: each window it hands out runs under its caller's context
// without its cancellation. Once hold is set, a flush that returns waits, before its error is read,
// until release closes; entered closes at the first such flush.
type detachedFlushClock struct {
	clock.Clock
	hold    atomic.Bool
	enter   sync.Once
	entered chan struct{}
	free    sync.Once
	release chan struct{}
}

func newDetachedFlushClock() *detachedFlushClock {
	return &detachedFlushClock{Clock: clock.Real(), entered: make(chan struct{}), release: make(chan struct{})}
}

func (c *detachedFlushClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	window, cancel := c.Clock.WithTimeout(context.WithoutCancel(ctx), d)
	return window, func() {
		if c.hold.Load() {
			c.enter.Do(func() { close(c.entered) })
			<-c.release
		}
		cancel()
	}
}

func (c *detachedFlushClock) unblock() { c.free.Do(func() { close(c.release) }) }

// The listener's shutdown can end a handover while its read of the kept lane is still confirming
// its publish: production's flush takes no context, so the read waits on until the link is cut,
// and the reconnect can finish before the bus names the flush's nats.ErrConnectionClosed. The
// shutdown, not the connection, ended that handover, so it writes nothing at ERROR, from every
// start that hands lanes over. The relay holds the read and its flush's PING; the row ends the
// handover, cuts the link, waits for the reconnect in place, and only then lets the flush's error
// be read.
func TestAHandoverTheShutdownEndsDuringALaneReadsFlushLogsNoError(t *testing.T) {
	t.Parallel()
	for _, start := range handoverStarts {
		t.Run(start.name, func(t *testing.T) {
			t.Parallel()
			flushes := newDetachedFlushClock()
			t.Cleanup(flushes.unblock)
			rig := newReportRig(t, "kept-report-shutdown-flush", nil, bus.WithWindowClock(flushes))
			conn := rig.harness.client.Connection()
			before := conn.Stats().Reconnects
			rig.holdLaneRead()
			ended, shutdown := start.run(t, rig)
			rig.awaitHeldLaneRead(t)
			flushes.hold.Store(true)
			shutdown()
			rig.relay.drop()
			testwait.Receive(t, "the lane read's flush to end at the cut", flushes.entered)
			testwait.Eventually(t, "the listener's connection to reconnect in place", func() bool {
				return rig.harness.client.Connection() == conn && conn.Status() == natsgo.CONNECTED && conn.Stats().Reconnects > before
			})
			flushes.unblock()
			testwait.Receive(t, "the handover the listener's shutdown ended to return", ended)

			rig.requireNoErrorLine(t, "the handover the listener's shutdown ended while its lane read's flush was pending")
		})
	}
}

// A walk whose forward failed because the connection was reconnecting forwarded nothing, so it
// left no copy unconfirmed, and the listener's shutdown that ends the handover in the pause after
// it writes it once below ERROR, naming the walk, from every start that hands lanes over.
func TestAHandoverTheShutdownEndsAfterAWalkTheReconnectFailedLogsNoError(t *testing.T) {
	t.Parallel()
	for _, start := range handoverStarts {
		t.Run(start.name, func(t *testing.T) {
			t.Parallel()
			rig := newReportRig(t, "kept-report-shutdown-walk", reconnectingForward)
			ended, shutdown := start.run(t, rig)
			awaitHandoverPause(t, rig.clk, roleKeepDrainRetryPause)
			shutdown()
			testwait.Receive(t, "the handover the listener's shutdown ended to return", ended)

			rig.requireNoErrorLine(t, "the handover the listener's shutdown ended in the pause after a walk the reconnect failed")
			rig.requireShutdownLine(t, walkLine)
		})
	}
}

// The rows that fail their first pass (lostRead) are the shape job 153462577272 hung in for 26
// minutes on a loaded runner, handOverSweptRole/grant_refused: a pass that failed before its walk
// pauses on the rig's clock, which only the row moves, so the forward the row waits for comes
// only once the row moves the clock past that pause (awaitPastPauses). Waited for with
// testwait.Receive, those rows wait until the test binary's give-up.
func TestAHandoverReportsAnActiveWalkFailureAtShutdown(t *testing.T) {
	t.Parallel()
	for _, start := range handoverStarts {
		for _, row := range []struct {
			name       string
			err        error
			connection bool
			// quiet is a failure the shutdown made itself (shutdownOwnFailure), and claimWriteHeld a
			// walk whose claim write the relay holds until the shutdown cancels it, which no forward
			// stand-in can do: the real forward takes no context.
			quiet, claimWriteHeld bool
			// unconfirmed is a walk that leaves the copy forward-unconfirmed: its own forward's send
			// went unanswered (bus.ErrUnacknowledged), so the stream may hold it, or it took over
			// a forward claim (forwardClaimed) and its forward failed.
			unconfirmed    bool
			forwardClaimed bool
			// lostRead is a handover whose first pass's read of the lane its connection lost, so
			// that pass pauses (roleKeepDrainRetryPause) and the walk is the next pass's.
			lostRead bool
		}{
			{name: "grant_refused", err: bus.ErrPublishDenied},
			{name: "grant_refused_after_a_lost_lane_read", err: bus.ErrPublishDenied, lostRead: true},
			{name: "other_failure", err: errors.New("forward service refused this message")},
			{name: "reconnecting", err: bus.ErrReconnecting, connection: true},
			{name: "request_lost", err: bus.ErrRequestLostWithConnection, connection: true},
			{name: "cancelled", claimWriteHeld: true, quiet: true},
			{name: "cancelled_after_a_lost_lane_read", claimWriteHeld: true, quiet: true, lostRead: true},
			{name: "publish_unconfirmed", err: disconnectedPublish("envoy.agent.ses_kept-report-active-walk"), quiet: true},
			{name: "publish_unconfirmed_while_reconnecting", err: errors.Join(bus.ErrReconnecting, disconnectedPublish("envoy.agent.ses_kept-report-active-walk")), connection: true},
			{name: "reconnecting_with_cancellation", err: errors.Join(bus.ErrReconnecting, context.Canceled), connection: true},
			{name: "grant_refused_with_cancellation", err: errors.Join(bus.ErrPublishDenied, context.Canceled)},
			{name: "grant_refused_with_reconnect", err: errors.Join(bus.ErrPublishDenied, bus.ErrReconnecting)},
			{name: "lost_after_it_may_have_stored", err: errors.Join(bus.ErrUnacknowledged, bus.ErrRequestLostWithConnection), unconfirmed: true},
			{name: "taken_over_forward_claim", err: bus.ErrReconnecting, unconfirmed: true, forwardClaimed: true},
		} {
			t.Run(start.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				held := newPausedForward(t)
				forward := func(attempt int) error {
					held.forward(attempt)
					return row.err
				}
				if row.claimWriteHeld {
					forward = nil
				}
				rig := newReportRig(t, "kept-report-active-walk", forward)
				if row.forwardClaimed {
					rig.leaveForwardClaim(t)
				}
				// The relay holds one write at a time: the lane read first where the row loses it,
				// and the walk's claim write once that read is lost, before the clock moves the
				// handover past its pause to the walk.
				holdClaimWrite := func() { rig.relay.arm("PUB "+bus.KeptRoleCursorSubject(rig.role)+" ", 1) }
				if row.lostRead {
					rig.holdLaneRead()
				} else if row.claimWriteHeld {
					holdClaimWrite()
				}
				ended, shutdown := start.run(t, rig)
				if row.lostRead {
					rig.loseHeldLaneRead(t)
					if row.claimWriteHeld {
						holdClaimWrite()
					}
				}
				if row.claimWriteHeld {
					awaitPastPauses(t, rig, "the relay to hold the walk's claim write", rig.relay.swallowed)
					shutdown()
				} else {
					awaitPastPauses(t, rig, "the handover's forward to start before shutdown", held.made)
					shutdown()
					held.letGo()
				}
				testwait.Receive(t, "the handover to report the active walk and return", ended)

				switch {
				case row.unconfirmed:
					rig.requireErrorLine(t, reportedError{unconfirmed: true, connection: true})
				case row.connection:
					rig.requireNoErrorLine(t, "the independent connection failure of the active walk at shutdown")
					rig.requireShutdownLine(t, walkLine)
				default:
					if row.quiet {
						rig.requireNoErrorLine(t, "the active walk the shutdown ended on its own failure")
					} else {
						rig.requireErrorLine(t, reportedError{carries: row.err.Error()})
					}
					if lines := linesIn(rig.harness.logs.String(), keptRoleShutdownLine, map[string]any{"role": rig.role}); len(lines) != 0 {
						t.Fatalf("the walk logged %d shutdown connection warnings, want none:\n%s", len(lines), rig.harness.logs.String())
					}
				}
			})
		}
	}
}

func TestAHandoverReportsAnActiveLaneReadAtShutdown(t *testing.T) {
	t.Parallel()
	for _, start := range handoverStarts {
		for _, connectionDown := range []bool{false, true} {
			name := "cancelled"
			if connectionDown {
				name = "connection_down"
			}
			t.Run(start.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				rig := newReportRig(t, "kept-report-active-read", nil, bus.WithWindowClock(clocktest.New(time.Now())))
				rig.holdLaneRead()
				ended, shutdown := start.run(t, rig)
				rig.awaitHeldLaneRead(t)
				if connectionDown {
					rig.takeDown(t)
				}
				shutdown()
				if connectionDown {
					// A disconnect can return the lane read before shutdown reaches retry;
					// that retry's detached claim read must finish before its report can.
					claimBound := rig.clk.Now().Add(listenerClaimReadTimeout)
					claimReading := testwait.Until(t, "the handover to return or arm its detached claim read's bound", func() (bool, bool) {
						select {
						case <-ended:
							return false, true
						default:
						}
						armed := slices.Contains(rig.clk.Armed(), claimBound)
						return armed, armed
					})
					if claimReading {
						rig.clk.Advance(listenerClaimReadTimeout)
					}
				}
				testwait.Receive(t, "the handover to report the active lane read and return", ended)

				rig.requireNoErrorLine(t, "the active lane read at shutdown")
				if connectionDown {
					rig.requireShutdownLine(t, laneReadLine)
				} else if lines := linesIn(rig.harness.logs.String(), keptRoleShutdownLine, map[string]any{"role": rig.role}); len(lines) != 0 {
					t.Fatalf("the read cancelled on a healthy connection logged %d shutdown connection warnings, want none:\n%s", len(lines), rig.harness.logs.String())
				}
			})
		}
	}
}

func TestAHandoverRetryRetainsItsReadFailureAtBothShutdownExits(t *testing.T) {
	t.Parallel()
	for _, duringClaimRead := range []bool{false, true} {
		boundary := "before_claim_read"
		if duringClaimRead {
			boundary = "during_claim_read"
		}
		for _, row := range []struct {
			name       string
			err        error
			connection bool
			// quiet is a failure the shutdown made itself (shutdownOwnFailure).
			quiet bool
		}{
			{name: "reconnecting", err: bus.ErrReconnecting, connection: true},
			{name: "request_lost", err: bus.ErrRequestLostWithConnection, connection: true},
			// A read the shutdown cancels while it waits for the reconnect returns both errors
			// (bus.reconnectWaitEnded), so the cancellation alone does not quiet it.
			{name: "reconnect_wait_cancelled", err: fmt.Errorf("bus: %w: %w", bus.ErrReconnecting, context.Canceled), connection: true},
			{name: "request_lost_with_cancellation", err: errors.Join(bus.ErrRequestLostWithConnection, context.Canceled), connection: true},
			// A stored request whose publish NATS disconnected during returns that error alone once
			// its context has ended, with no cancellation in it (bus.Client.requestConfirmed).
			{name: "publish_unconfirmed", err: disconnectedPublish("$JS.API.STREAM.MSG.GET." + bus.Stream), quiet: true},
			{name: "publish_unconfirmed_while_reconnecting", err: errors.Join(bus.ErrReconnecting, disconnectedPublish("$JS.API.STREAM.MSG.GET."+bus.Stream)), connection: true},
			{name: "other_failure", err: errors.New("the kept lane read returned an invalid answer")},
			{name: "cancelled", err: context.Canceled, quiet: true},
		} {
			t.Run(boundary+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				rig := newReportRig(t, "kept-report-retry-shutdown", nil)
				ctx, shutdown := context.WithCancel(testwait.Context(t))
				t.Cleanup(shutdown)
				lane := keptLaneHandover{lane: keptLane{role: rig.role}, cfg: &rig.cfg, guard: heldKeptRoleGuard(t, rig.cfg.roleKeepDrains, rig.role)}
				if duringClaimRead {
					rig.relay.arm("PUB $JS.API.STREAM.MSG.GET.KV_"+bus.RoleClaimBucket+" ", 1)
				} else {
					shutdown()
				}
				retried := make(chan bool, 1)
				go func() {
					retried <- lane.retry(ctx, laneReadLine, keptLaneHeadReadBound(), row.err)
				}()
				if duringClaimRead {
					testwait.Receive(t, "retry's detached claim read to reach the relay before shutdown", rig.relay.swallowed)
					shutdown()
					rig.clk.AwaitArmedAt(t, "the bound of retry's detached claim read", rig.clk.Now().Add(listenerClaimReadTimeout))
					rig.clk.Advance(listenerClaimReadTimeout)
				}
				if again := testwait.Receive(t, "retry to return after shutdown without scheduling another pass", retried); again {
					t.Fatal("retry scheduled another pass after shutdown")
				}

				// Calling retry directly separates its two exits from the earlier head-read
				// cancellation and the later walk, either of which can hide the original read.
				failure := endedKeptRoleDrain(ctx)
				if standing := lane.failure(); standing.err != nil {
					failure.lanes = append(failure.lanes, standing)
					reportKeptRoleDrain(rig.cfg, rig.role, failure)
				}
				switch {
				case row.connection:
					rig.requireNoErrorLine(t, "the independent connection failure retained by retry at shutdown")
					rig.requireShutdownLine(t, laneReadLine)
				default:
					if row.quiet {
						rig.requireNoErrorLine(t, "the read the shutdown ended on its own failure")
					} else {
						rig.requireErrorLine(t, reportedError{carries: row.err.Error()})
					}
					if lines := linesIn(rig.harness.logs.String(), keptRoleShutdownLine, map[string]any{"role": rig.role}); len(lines) != 0 {
						t.Fatalf("retry logged %d shutdown connection warnings, want none:\n%s", len(lines), rig.harness.logs.String())
					}
				}
			})
		}
	}
}

// A walk that forwarded the copy and then could not confirm it, because the connection dropped with
// the confirm sent and before the stream stored it, left that copy unconfirmed: the next walk
// forwards it again. An answer of the lane is no proof of what became of it, so the failure still
// stands when the pass after the pause finds the lane read past the copy, and the handover that
// then ends reports it at ERROR, saying so. The relay holds the confirm's write once the walk has
// sent it, so the stream never stores it, and then drops the connection, which the client dials
// again at once (WithPromptReconnect): the write's answer is lost with its connection, and the
// handover finds the cursor short of the copy whether it reads it back before the reconnect or
// after. A confirm refused unsent while the connection is down would prove nothing here: the
// handover sends that one again once the connection is back, and it lands.
//
// The control is this row with the relay holding nothing: the confirm lands, the copy is reported
// and the lane drains, so the handover ends with no pause and nothing to report, and the row fails
// at its check of the pause.
func TestAHandoverReportsAWalkThatLeftACopyUnconfirmedThoughTheLaneAnswers(t *testing.T) {
	t.Parallel()
	held := newPausedForward(t)
	rig := newReportRig(t, "kept-report-unconfirmed", held.forward)
	ended, _ := keepStart.run(t, rig)
	awaitPastPauses(t, rig, "the walk's forward of the copy", held.made)
	rig.relay.arm("PUB "+bus.KeptRoleCursorSubject(rig.role)+" ", 1)
	held.letGo()
	testwait.Receive(t, "the relay to hold the walk's confirm of the copy", rig.relay.swallowed)
	rig.relay.drop()
	if !rig.pausedBeforeItEnded(t, ended) {
		t.Fatalf("the handover ended at the walk that left the copy unconfirmed, before a pass read the lane past it:\n%s", rig.harness.logs.String())
	}
	rig.moveCursorPastTheCopy(t)
	rig.clk.Advance(roleKeepDrainRetryPause)
	testwait.Receive(t, "the handover to end on a lane read past the copy", ended)

	rig.requireErrorLine(t, reportedError{unconfirmed: true, connection: true})
}

// What still stands at a handover's end is reported at ERROR, with what the line says of
// it: a read that failed otherwise at the listener's shutdown, a walk that left a copy unconfirmed
// at the shutdown, a read the reconnect failed when the handover's window, not the shutdown, ended
// it, and a discovery of the keep-time lanes that the reconnect ended, whose error does not say
// that it is the discovery's, in a handover that went on to hand its default lane over.
func TestAHandoverReportsAtErrorAFailureThatStillStands(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		// holds is whether the rig's first forward is held (pausedForward) rather than made at once.
		holds bool
		// drive starts the rig's handover and returns once it has returned.
		drive func(t *testing.T, rig *reportRig, held *pausedForward)
		want  reportedError
	}{
		{
			name: "a lane read that failed otherwise at the shutdown",
			drive: func(t *testing.T, rig *reportRig, _ *pausedForward) {
				if _, err := rig.harness.client.PublishCursorAt(testwait.Context(t), bus.KeptRoleCursorSubject(rig.role), []byte("{"), 0); err != nil {
					t.Fatalf("write a cursor no read can decode: %v", err)
				}
				ended, shutdown := keepStart.run(t, rig)
				awaitHandoverPause(t, rig.clk, roleKeepDrainRetryPause)
				shutdown()
				testwait.Receive(t, "the handover the listener's shutdown ended to return", ended)
			},
			want: reportedError{carries: "kept-lane cursor stored at"},
		},
		{
			name:  "a walk that left a copy unconfirmed at the shutdown",
			holds: true,
			drive: func(t *testing.T, rig *reportRig, held *pausedForward) {
				ended, shutdown := keepStart.run(t, rig)
				awaitPastPauses(t, rig, "the walk's forward of the copy", held.made)
				rig.takeDown(t)
				shutdown()
				held.letGo()
				testwait.Receive(t, "the handover the listener's shutdown ended to return", ended)
			},
			want: reportedError{unconfirmed: true, connection: true},
		},
		{
			name: "a lane read its connection lost when the window ended",
			drive: func(t *testing.T, rig *reportRig, _ *pausedForward) {
				rig.holdLaneRead()
				ended, _ := keepStart.run(t, rig)
				rig.awaitHeldLaneRead(t)
				// The window ends half a pause before the pause after the lost read would end, so
				// the handover ends in that pause and reads nothing again.
				rig.clk.Advance(roleKeepHandoverWindow - roleKeepDrainRetryPause/2)
				rig.relay.drop()
				awaitHandoverPause(t, rig.clk, roleKeepDrainRetryPause)
				rig.clk.Advance(roleKeepDrainRetryPause / 2)
				testwait.Receive(t, "the handover its window ended to return", ended)
			},
			want: reportedError{windowEnded: true, connection: true},
		},
		{
			name: "a discovery the reconnect ended while the default lane was handed over",
			drive: func(t *testing.T, rig *reportRig, _ *pausedForward) {
				rig.takeDown(t)
				rig.clock.watch()
				ended, _ := keepStart.run(t, rig)
				rig.clk.AwaitArmedAt(t, "the bound of the discovery of the keep-time lanes", rig.clk.Now().Add(roleKeepDrainWindow))
				rig.clk.Advance(roleKeepDrainWindow)
				testwait.Receive(t, "the discovery of the keep-time lanes to return", rig.clock.released)
				mendRelay(rig.relay)
				testwait.Receive(t, "the handover to end once it handed the default lane over", ended)
				rig.requireForwarded(t)
			},
			want: reportedError{discovery: true, connection: true},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			held := newPausedForward(t)
			var forward func(int) error
			if test.holds {
				forward = held.forward
			}
			rig := newReportRig(t, "kept-report-error", forward)
			test.drive(t, rig, held)
			rig.requireErrorLine(t, test.want)
		})
	}
}
