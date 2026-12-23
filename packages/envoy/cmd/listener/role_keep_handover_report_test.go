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

const keptRoleDrainFailedLine = "listener kept role drain failed"

const keptRoleShutdownLine = "listener kept role drain stopped at the listener's shutdown on a failure of its NATS connection"

const (
	laneReadLine = "listener kept role message could not read the role's kept lane"
	walkLine     = "listener kept role drain could not walk the role's kept lane"
)

func connectionFailure(message string) bool {
	return strings.Contains(message, bus.ErrReconnecting.Error()) || strings.Contains(message, bus.ErrRequestLostWithConnection.Error())
}

func reconnectingForward(int) error { return bus.Reconnecting(natsgo.ErrConnectionReconnecting) }

func disconnectedPublish(subject string) error {
	return fmt.Errorf("bus: %w: NATS disconnected during the publish to %q", bus.ErrPublishUnconfirmed, subject)
}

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

func mendRelay(relay *listenerRelay) { relay.severed.Store(false) }

type reportRig struct {
	harness  listenerDeliveryHarness
	relay    *listenerRelay
	clock    *releaseSignalClock
	clk      *clocktest.Fake
	cfg      listenerDeliveryHandlerConfig
	role     string
	kept     keptRoleCopy
	forwards chan string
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
	kept, err := keepRoleMessage(rig.cfg, role, listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-00"), bus.Keep{})
	if err != nil {
		t.Fatalf("keep the copy; the listener log says why:\n%s", harness.logs.String())
	}
	rig.kept = kept
	claimRoleWith(t, harness, "ses_"+role, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	return rig
}

type handoverStart struct {
	name string
	run  func(t *testing.T, r *reportRig) (ended <-chan struct{}, shutdown func())
}

var keepStart = handoverStart{name: "runKeptRoleDrain", run: func(_ *testing.T, r *reportRig) (<-chan struct{}, func()) {
	return r.startAsync(runKeptRoleDrain), r.cfg.roleKeepDrains.end
}}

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

func (r *reportRig) startAsync(run func(context.Context, listenerDeliveryHandlerConfig, string)) <-chan struct{} {
	ended := make(chan struct{})
	startHandover(r.cfg, r.role, func(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) {
		defer close(ended)
		run(ctx, cfg, role)
	})
	return ended
}

func (r *reportRig) holdLaneRead() {
	r.relay.arm(`"last_by_subj":"`+bus.KeptRoleSubject(r.role)+`"`, 1)
}

func (r *reportRig) awaitHeldLaneRead(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the relay to hold the handover's read of role "+r.role+"'s kept lane", r.relay.swallowed)
}

func (r *reportRig) loseHeldLaneRead(t *testing.T) {
	t.Helper()
	r.awaitHeldLaneRead(t)
	r.relay.drop()
}

func (r *reportRig) takeDown(t *testing.T) {
	t.Helper()
	r.relay.cut()
	testwait.Eventually(t, "the client to find its connection to its server gone", func() bool {
		return r.harness.client.Connection().Status() == natsgo.RECONNECTING
	})
}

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

func (r *reportRig) moveCursorPastTheCopy(t *testing.T) {
	t.Helper()
	r.writeCursor(t, func(bus.KeptRoleCursor) bus.KeptRoleCursor { return bus.KeptRoleCursor{Kept: r.kept.sequence} })
}

func (r *reportRig) leaveForwardClaim(t *testing.T) {
	t.Helper()
	r.writeCursor(t, func(c bus.KeptRoleCursor) bus.KeptRoleCursor {
		return bus.KeptRoleCursor{Kept: c.Kept, ForwardUnconfirmed: r.kept.sequence}
	})
}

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

func (r *reportRig) requireNoErrorLine(t *testing.T, what string) {
	t.Helper()
	if line := firstErrorLine(r.harness.logs.String()); line != "" {
		t.Fatalf("%s logged at ERROR: %s", what, line)
	}
}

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

type reportedError struct {
	unconfirmed, windowEnded, discovery bool
	connection                          bool
	carries                             string
}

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
			name                  string
			err                   error
			connection            bool
			quiet, claimWriteHeld bool
			unconfirmed           bool
			forwardClaimed        bool
			lostRead              bool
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
			quiet      bool
		}{
			{name: "reconnecting", err: bus.ErrReconnecting, connection: true},
			{name: "request_lost", err: bus.ErrRequestLostWithConnection, connection: true},
			{name: "reconnect_wait_cancelled", err: fmt.Errorf("bus: %w: %w", bus.ErrReconnecting, context.Canceled), connection: true},
			{name: "request_lost_with_cancellation", err: errors.Join(bus.ErrRequestLostWithConnection, context.Canceled), connection: true},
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
		name  string
		holds bool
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
