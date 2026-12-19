package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The row that needs the stop's own shares is in role_lane_stop_share_test.go.

// keptLine is the line of a message the role lane kept on its role's kept lane
// (keepRoleLaneMessage).
const keptLine = "listener kept role message for the role's next holder"

// claimFor registers holder as a live session and gives it role (claimRoleWith).
func claimFor(t *testing.T, harness listenerDeliveryHarness, role, holder string) {
	t.Helper()
	claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
}

// laneMessage is one role message on role's lane, which every forward path takes as a new message.
func laneMessage(t *testing.T, role, key string) (contracts.Envelope, *natsgo.Msg) {
	t.Helper()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, key)
	item.Payload = `{"type":"worker-queued"}`
	return item, &natsgo.Msg{Data: marshalListenerEnvelope(t, item)}
}

// A forward the stream did not answer in its window: it left the process, so it may be stored
// (forwardMayBeStored), and no rule ends it without a read (roleForwardEnded).
var stalledForward = fmt.Errorf("bus: flush publish: %w", natsgo.ErrTimeout)

// A message pinned to its holder when the listener stops makes its forward once more under one
// deadline inside the drain's wait (keepHeldNow), and ends under the stop rule when that forward's
// outcome is unknown again, with no keep: each step is given a window that ends before the wait
// does, so the message's own line comes before the main client's drain and the process's exit.
// Here the forward once more stalls until its window ends, and the row reads the window it was
// given, so its verdict does not depend on how fast this machine runs. Before the deadline the
// forward once more took its own 2 s and the keep its own 2 s after it, one after another, against
// a wait of 2 s, so the message could be cut off by the exit with no line of its own; and a keep
// after a forward whose outcome is unknown would hand the role's next holder a second copy.
func TestAPinnedMessageAtTheStopEndsInsideTheDrainsWait(t *testing.T) {
	// Not parallel: the forward once more must start within keepHeldNow's shared 1.75 s deadline.
	harness := newListenerDeliveryHarness(t)
	const role = "pinned-at-the-stop-stalled"
	claimFor(t, harness, role, "ses_pinned_stalled")
	var forwarder *roleForwarder
	var forwards atomic.Int32
	var mu sync.Mutex
	var forwardEnds, keepEnds []time.Time
	cfg := harness.config
	cfg.forwardRole = func(_ context.Context, _ string, _ contracts.Envelope, _ string, timeout time.Duration, _ bus.Keep, _ holdBound) (func() (bus.StoredAck, error), error) {
		first := forwards.Add(1) == 1
		end := time.Now().Add(timeout)
		return func() (bus.StoredAck, error) {
			if first {
				forwarder.stopHolding()
				return bus.StoredAck{}, stalledForward
			}
			mu.Lock()
			forwardEnds = append(forwardEnds, end)
			mu.Unlock()
			// The stall is the fault the row stands in: a forward whose flush runs out the whole
			// window the lane gave it. Its span is that window, which the row reads (forwardEnds)
			// against the drain's wait, so how long the sleep takes on this machine decides nothing.
			time.Sleep(time.Until(end))
			return bus.StoredAck{}, stalledForward
		}, nil
	}
	cfg.keepPublish = func(ctx context.Context, _ string, _ contracts.Envelope, _ string, _ bus.Keep) (bus.StoredAck, error) {
		deadline, _ := ctx.Deadline()
		mu.Lock()
		keepEnds = append(keepEnds, deadline)
		mu.Unlock()
		<-ctx.Done()
		return bus.StoredAck{}, ctx.Err()
	}
	cfg = wireTestRoleForwarder(t, cfg)
	forwarder = cfg.roleForwards
	item, msg := laneMessage(t, role, "pinned-at-the-stop-stalled")

	coreNATSDeliveryHandler(cfg)(msg)
	testwait.Until(t, "the message whose forward stalled to be parked at the stop", func() (int, bool) {
		parked := countLogged(harness.logs.String(), roleParkedLine, item.EventID)
		return parked, parked == 1
	})
	forwarder.keepHeldNow()
	// The drain's wait, as roleLane.drain sets it once it has released the held messages: no
	// step of a held message's end may be given longer than this.
	waitEnds := time.Now().Add(roleForwardTimeout)
	forwarder.settled(t)

	mu.Lock()
	defer mu.Unlock()
	if got := forwards.Load(); got != 2 {
		t.Fatalf("the lane made %d forwards, want 2: the one that stalled before the stop and its forward once more at it", got)
	}
	for _, end := range forwardEnds {
		if end.After(waitEnds) {
			t.Errorf("the forward once more at the stop was given until %s, %s past the end of the drain's wait", end.Format(time.RFC3339Nano), end.Sub(waitEnds))
		}
	}
	if len(keepEnds) != 0 {
		t.Fatalf("the message made %d keeps after its forward once more, whose outcome is unknown, want none:\n%s", len(keepEnds), harness.logs.String())
	}
	if got := countLogged(harness.logs.String(), roleHeldUnkeptLine, item.EventID); got != 1 {
		t.Fatalf("%d lines say the message was not kept, want 1: the message no step could store ends with its own line:\n%s", got, harness.logs.String())
	}
}

// clockOnLine is a log writer that moves a test's clock the first time the listener logs line:
// for roleHeldLine, after a hold has judged its bound for the wait it sets and before that wait
// ends, which is what a wait that ends late - a process paused, a clock that moved - finds.
type clockOnLine struct {
	logs io.Writer
	line []byte
	once sync.Once
	move func()
}

func (c *clockOnLine) Write(p []byte) (int, error) {
	if bytes.Contains(p, c.line) {
		c.once.Do(c.move)
	}
	return c.logs.Write(p)
}

// An unpinned message whose hold wait crosses the 71 h bound is kept, not forwarded
// again. The first forward sends nothing, and the fake clock passes the bound only
// after the hold arms its wait. A retry would reach the holder: only the bound keeps
// the sole copy on the role's kept lane, under held_past_bound.
func TestAnUnpinnedMessageWhoseHoldWaitCrossesItsBoundIsKeptWithoutAnotherForward(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role, holder = "hold-wait-crosses-bound", "ses_hold_wait_crosses_bound"
	claimFor(t, harness, role, holder)
	fake := clocktest.New(time.Now())
	var forwards atomic.Int32
	cfg := harness.config
	cfg.now, cfg.clock = fake.Now, fake
	forward := cfg.forwardRole
	cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep, bound holdBound) (func() (bus.StoredAck, error), error) {
		if forwards.Add(1) == 1 {
			return nil, fmt.Errorf("%w: the connection was not back before the window ended", bus.ErrNotSent)
		}
		return forward(ctx, subject, item, msgID, timeout, keep, bound)
	}
	cfg = wireTestRoleForwarder(t, cfg)
	probe := exceptionProbe(t, harness.client)
	item, msg := laneMessage(t, role, "hold-wait-crosses-bound")

	coreNATSDeliveryHandler(cfg)(msg)
	fake.AwaitArmedAt(t, "the message's first hold wait", fake.Now().Add(roleHoldFirst))
	fake.Advance(roleHoldBound + time.Second)
	cfg.roleForwards.settled(t)

	logs := harness.logs.String()
	if got := forwards.Load(); got != 1 {
		t.Errorf("the lane made %d forward attempts, want 1: the hold wait crossed the 71 h bound", got)
	}
	if kept := linesIn(logs, keptLine, map[string]any{"event_id": item.EventID}); len(kept) != 1 || kept[0]["reason"] != string(roleKeptPastHoldBound) {
		t.Errorf("the message's kept lines are %v, want one naming %s:\n%s", kept, roleKeptPastHoldBound, logs)
	}
	if got := countLogged(logs, hourForwardLine, item.EventID); got != 0 {
		t.Errorf("the message ended forwarded %d times, want none after its hold wait crossed the bound:\n%s", got, logs)
	}
	if held := linesIn(logs, roleHeldLine, map[string]any{"event_id": item.EventID}); len(held) != 1 || held[0]["attempt"] != float64(1) {
		t.Errorf("the message's held lines are %v, want one counting attempt 1:\n%s", held, logs)
	}
	if stored := storedOnSubjects(t, harness.client, contracts.LegacyAgentSubject(holder), holder); stored != 0 {
		t.Errorf("the holder's subject holds %d copies, want none after the hold bound", stored)
	}
	if stored := storedOnSubjects(t, harness.client, bus.KeptRoleSubject(role), role); stored != 1 {
		t.Errorf("the role's kept lane holds %d copies, want one after the hold bound", stored)
	}
	if errors := errorLinesOf(logs, item.EventID); len(errors) != 1 || errors[0]["msg"] != roleHeldLine {
		t.Errorf("the message's ERROR lines are %v, want only its first hold:\n%s", errors, logs)
	}
	noException(t, probe)
}

// A held message whose wait ends past its hold bound makes no forward: the bound is judged where
// the attempt starts, not only when the wait is set. The listener's clock passes the bound - and
// the stream's duplicate window past it - while the first hold waits. A message resolved again
// after a forward that left nothing on the wire is kept on its role's kept lane under
// held_past_bound. One pinned to its holder after a forward that may be stored is not kept either,
// since that forward's outcome is unknown and a forward once more past the duplicate window would
// be no duplicate of it: it is held again at its bound, and ends at the stop under the stop rule as
// stop_unknown. A message whose role's claim ended while its hold waited is kept under
// held_past_bound too, not as a role nobody claims: past the bound the wait's end is the message's
// end there, with no resolution of the role's holder, which would keep it under unclaimed. Before,
// the hold judged only the wait it set, and the late wake forwarded the message. The holds wait on
// a fake clock the row moves.
func TestAHeldMessageWhoseWaitEndsPastItsBoundMakesNoForward(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		first     error
		pinned    bool
		claimEnds bool
	}{
		{"resolved again", fmt.Errorf("%w: the window was spent before the publish", bus.ErrNotSent), false, false},
		{"pinned to its holder", stalledForward, true, false},
		{"resolved again after its role's claim ended", fmt.Errorf("%w: the window was spent before the publish", bus.ErrNotSent), false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			harness := newListenerDeliveryHarness(t)
			const role, holder = "held-past-its-bound", "ses_held_past_bound"
			claimFor(t, harness, role, holder)
			var clock atomic.Int64
			clock.Store(time.Now().UnixNano())
			var forwards atomic.Int32
			fake := clocktest.New(time.Now())
			cfg := harness.config
			cfg.now = func() time.Time { return time.Unix(0, clock.Load()) }
			cfg.clock = fake
			cfg.logger = logging.NewWithWriter("test", &clockOnLine{logs: harness.logs, line: []byte(roleHeldLine), move: func() {
				clock.Add(int64(roleHoldBound + roleKeepWindow + time.Hour))
			}})
			cfg.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
				if forwards.Add(1) == 1 {
					return row.first
				}
				return nil
			})
			cfg = wireTestRoleForwarder(t, cfg)
			item, msg := laneMessage(t, role, "held-past-its-bound")
			var probe *natsgo.Subscription
			if row.claimEnds {
				probe = exceptionProbe(t, harness.client)
			}

			coreNATSDeliveryHandler(cfg)(msg)
			fake.AwaitArmedAt(t, "the first hold's wait", fake.Now().Add(roleHoldFirst))
			if row.claimEnds {
				// The holder gives the role up while the message's hold waits. The claim names no
				// process, so the release is the forced one DELETE /v1/interests/<session_id> makes.
				if _, err := harness.registry.Remove(testwait.Context(t), holder, []string{contracts.RoleTopicPrefix + role}, store.RoleReleaseAuthority{Force: true}); err != nil {
					t.Fatalf("release %s's claim of %s: %v", holder, role, err)
				}
				if claim, err := harness.registry.RoleClaim(testwait.Context(t), role); err != nil || claim.HolderSessionID != "" {
					t.Fatalf("role %s's claim after %s released it is %+v (read error %v), want none", role, holder, claim, err)
				}
			}
			fake.Advance(roleHoldFirst)
			if row.pinned {
				fake.AwaitArmedAt(t, "the hold at the bound of the message whose forward may be stored", fake.Now().Add(2*roleHoldFirst))
				cfg.roleForwards.stopHolding()
				cfg.roleForwards.keepHeldNow()
			}
			cfg.roleForwards.settled(t)

			logs := harness.logs.String()
			if got := forwards.Load(); got != 1 {
				t.Fatalf("the lane made %d forwards, want only the first: none starts past the hold bound:\n%s", got, logs)
			}
			if got := countLogged(logs, hourForwardLine, item.EventID); got != 0 {
				t.Fatalf("the message was forwarded %d times past its bound, want none:\n%s", got, logs)
			}
			kept := linesIn(logs, keptLine, map[string]any{"event_id": item.EventID})
			if !row.pinned {
				if len(kept) != 1 || kept[0]["reason"] != string(roleKeptPastHoldBound) {
					t.Fatalf("kept lines %v, want one naming %s:\n%s", kept, roleKeptPastHoldBound, logs)
				}
				if row.claimEnds {
					if stored := storedOnSubjects(t, harness.client, bus.KeptRoleSubject(role), role); stored != 1 {
						t.Fatalf("the role's kept lane holds %d copies, want the one kept at the bound", stored)
					}
					if onLane, ok := readKeptRoleMessage(t, harness.client, role); !ok || onLane.EventID != item.EventID {
						t.Fatalf("the role's kept copy is %+v (present %v), want event %s", onLane, ok, item.EventID)
					}
					noException(t, probe)
				}
				return
			}
			if len(kept) != 0 {
				t.Fatalf("kept lines %v, want none: the forward that pinned the message may be stored:\n%s", kept, logs)
			}
			ends := linesIn(logs, roleHeldUnkeptLine, map[string]any{"event_id": item.EventID})
			if len(ends) != 1 || ends[0]["delivery_status"] != roleStopUnknownStatus || ends[0]["no_forward"] == nil {
				t.Fatalf("the stop rule's lines %v, want one naming %s and why no forward was made:\n%s", ends, roleStopUnknownStatus, logs)
			}
		})
	}
}

// A forward queued behind its holder's earlier one while the listener's clock passes the message's
// hold bound is not made when the worker takes it: the bound is judged where the forward starts,
// and the message is kept on its role's kept lane under held_past_bound. The holder's first forward
// blocks in its publish while the second message queues behind it and the clock moves. Before,
// the worker forwarded it, past the stream's duplicate window.
func TestAForwardQueuedPastItsBoundIsKeptNotMade(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role = "queued-past-its-bound"
	claimFor(t, harness, role, "ses_queued_past_bound")
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	entered, release := make(chan struct{}), make(chan struct{})
	var forwards atomic.Int32
	cfg := harness.config
	cfg.now = func() time.Time { return time.Unix(0, clock.Load()) }
	cfg.forwardRole = func(context.Context, string, contracts.Envelope, string, time.Duration, bus.Keep, holdBound) (func() (bus.StoredAck, error), error) {
		if forwards.Add(1) == 1 {
			close(entered)
			<-release
		}
		return func() (bus.StoredAck, error) { return bus.StoredAck{}, nil }, nil
	}
	cfg = wireTestRoleForwarder(t, cfg)
	handler := coreNATSDeliveryHandler(cfg)
	first, firstMsg := laneMessage(t, role, "queued-past-its-bound-first")
	second, secondMsg := laneMessage(t, role, "queued-past-its-bound-second")

	handler(firstMsg)
	<-entered
	handler(secondMsg)
	clock.Add(int64(roleHoldBound + roleKeepWindow + time.Hour))
	close(release)
	cfg.roleForwards.settled(t)

	logs := harness.logs.String()
	if got := forwards.Load(); got != 1 {
		t.Fatalf("the lane made %d forwards, want only the first, started inside the bound:\n%s", got, logs)
	}
	if got := countLogged(logs, hourForwardLine, first.EventID); got != 1 {
		t.Fatalf("the first message was forwarded %d times, want 1:\n%s", got, logs)
	}
	if kept := linesIn(logs, keptLine, map[string]any{"event_id": second.EventID, "reason": string(roleKeptPastHoldBound)}); len(kept) != 1 {
		t.Fatalf("kept lines %v for the queued message, want one naming %s:\n%s", kept, roleKeptPastHoldBound, logs)
	}
}

// A keep at the hold bound that fails on NATS ends nothing: the failure proves no rule refused the
// message, so the lane holds it again for that keep alone and makes it again after the hold's wait,
// with no forward past the bound, until the stream stores it. The message's forwards leave nothing
// on the wire, so no forward of it may be stored and it is pinned to no holder; the second moves
// the listener's clock to roleHoldFirst short of the bound, so its hold keeps the message at once.
// The first two keeps fail as a keep whose connection is not back in time does, and the third
// stores the message: one kept copy under held_past_bound, no exception, two forwards and no more,
// and one ERROR line for the message, its first hold's.
func TestAKeepAtTheHoldBoundThatFailsOnNATSIsMadeAgainUntilItStores(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role = "keep-at-bound-again"
	claimFor(t, harness, role, "ses_keep_at_bound_again")
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	var forwards, keeps atomic.Int32
	cfg := harness.config
	cfg.now = func() time.Time { return time.Unix(0, clock.Load()) }
	cfg.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
		if forwards.Add(1) == 2 {
			clock.Add(int64(roleHoldBound - roleHoldFirst))
		}
		return fmt.Errorf("%w: the connection was not back before the window ended", bus.ErrNotSent)
	})
	cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
		if keeps.Add(1) <= 2 {
			return bus.StoredAck{}, fmt.Errorf("bus: %w: %w", bus.ErrReconnecting, context.DeadlineExceeded)
		}
		return harness.client.PublishStoredAckKeptFor(ctx, subject, item, msgID, keep)
	}
	cfg = wireTestRoleForwarder(t, cfg)
	probe := exceptionProbe(t, harness.client)
	item, msg := laneMessage(t, role, "keep-at-bound-again")

	coreNATSDeliveryHandler(cfg)(msg)
	cfg.roleForwards.settled(t)

	logs := harness.logs.String()
	if kept := linesIn(logs, keptLine, map[string]any{"event_id": item.EventID, "reason": string(roleKeptPastHoldBound)}); len(kept) != 1 {
		t.Fatalf("kept lines %v, want one naming %s:\n%s", kept, roleKeptPastHoldBound, logs)
	}
	if got := keeps.Load(); got != 3 {
		t.Fatalf("the lane made %d keeps, want 3: two that failed on NATS, each made again, and the one that stored:\n%s", got, logs)
	}
	if got := forwards.Load(); got != 2 {
		t.Fatalf("the lane made %d forwards, want 2: two attempts, and none at the bound or after a keep:\n%s", got, logs)
	}
	if stored := storedOnSubjects(t, harness.client, bus.KeptRoleSubject(">"), role); stored != 1 {
		t.Fatalf("the role's kept lane holds %d copies, want 1", stored)
	}
	if errorLines := errorLinesOf(logs, item.EventID); len(errorLines) != 1 || errorLines[0]["msg"] != roleHeldLine {
		t.Fatalf("ERROR lines for %s: %v, want the first hold's alone:\n%s", item.EventID, errorLines, logs)
	}
	noException(t, probe)
}
