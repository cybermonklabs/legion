package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// This row names the stop's deadline and its shares (keepHeldNow's end, roleStopLineReserve,
// roleStopForwardMin), which the forwarder before it did not have; the rows that build against it
// are in role_lane_deadline_rows_test.go.

// A pinned message the stop reaches with too little of its deadline left for a forward once more
// (reforwardShare, roleStopForwardMin) makes no forward and, the outcome of the forward that
// pinned it unknown, no keep either: it ends at once under the stop rule as stop_unknown, its line
// naming why no forward was made. The forward that pins it is still in flight at the stop, and
// ends only when what is left of the stop's deadline is under roleStopForwardMin.
func TestAPinnedMessageTheStopLeavesNoTimeToForwardEndsAtOnceUnderTheStopRule(t *testing.T) {
	// Not parallel: time.Sleep consumes keepHeldNow's 1.75 s deadline down to roleStopForwardMin before releasing the forward.
	harness := newListenerDeliveryHarness(t)
	const role = "pinned-at-the-stop-late"
	claimFor(t, harness, role, "ses_pinned_late")
	entered, release := make(chan struct{}), make(chan struct{})
	var forwards atomic.Int32
	cfg := harness.config
	cfg.forwardRole = func(context.Context, string, contracts.Envelope, string, time.Duration, bus.Keep, holdBound) (func() (bus.StoredAck, error), error) {
		if forwards.Add(1) > 1 {
			return func() (bus.StoredAck, error) { return bus.StoredAck{}, nil }, nil
		}
		return func() (bus.StoredAck, error) {
			close(entered)
			<-release
			return bus.StoredAck{}, stalledForward
		}, nil
	}
	cfg = wireTestRoleForwarder(t, cfg)
	forwarder := cfg.roleForwards
	item, msg := laneMessage(t, role, "pinned-at-the-stop-late")

	coreNATSDeliveryHandler(cfg)(msg)
	<-entered
	forwarder.stopHolding()
	keepBy := forwarder.keepHeldNow().Add(-roleStopLineReserve)
	// The stop's share is the row's subject: the forward that pins the message ends only once less
	// than roleStopForwardMin of the stop's deadline is left, and that deadline runs on the
	// listener's clock (keepHeldNow, reforwardShare), which this harness leaves on the wall clock,
	// so the row spends it on the wall clock too.
	time.Sleep(time.Until(keepBy.Add(-roleStopForwardMin)))
	close(release)
	forwarder.settled(t)

	logs := harness.logs.String()
	if got := forwards.Load(); got != 1 {
		t.Fatalf("the lane made %d forwards, want only the one in flight at the stop:\n%s", got, logs)
	}
	ends := linesIn(logs, roleHeldUnkeptLine, map[string]any{"event_id": item.EventID})
	if len(ends) != 1 || ends[0]["delivery_status"] != roleStopUnknownStatus || ends[0]["no_forward"] != errStopLeftNoForward.Error() {
		t.Fatalf("the stop rule's lines %v, want one naming %s and that the stop left no time for a forward:\n%s", ends, roleStopUnknownStatus, logs)
	}
	if kept := linesIn(logs, keptLine, map[string]any{"event_id": item.EventID}); len(kept) != 0 {
		t.Fatalf("kept lines %v, want none: the forward that pinned the message may be stored:\n%s", kept, logs)
	}
}

// A pinned message the stop reaches ends by whether its pinned holder's session record is read
// inside its share of the stop's deadline (reforwardShare), on the listener's clock. Read inside
// the share, the message makes its forward once more to that holder under the same Nats-Msg-Id and
// ends forwarded, with no ERROR. Still unread when the share runs out, it makes no forward once more
// and, the outcome of the forward that pinned it unknown, no keep either: it ends under the stop
// rule as stop_unknown, with one ERROR line that names it and the share's deadline, and no
// delivery. The forward that pins it is in flight at the stop, which cuts it, as in
// TestAForwardWhoseAcknowledgementIsLateAtTheStopEndsForwarded, and the record's read goes through
// a proxy that holds it. The configuration's clock is a fake only the row moves, so how soon this
// machine answers decides neither end: the first releases the read with the share still standing,
// and the second moves the clock to the share's end with the read held.
func TestAPinnedMessageAtTheStopIsForwardedOrEndsUnderTheStopRuleByItsShare(t *testing.T) {
	t.Parallel()
	for _, readInTheShare := range []bool{true, false} {
		name := "a holder read past the share ends it under the stop rule"
		if readInTheShare {
			name = "a holder read inside the share forwards it once more"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			role := "pinned-share-" + strconv.FormatBool(readInTheShare)
			holder := "ses_pinned_share_" + strconv.FormatBool(readInTheShare)
			claimFor(t, harness, role, holder)
			proxy := testnats.StartProxy(t, testnats.URL(t))
			sessions, err := session.OpenSessionRegistry(t.Context(), testnats.Connect(t, proxy.URL()), session.WithSessionReplicas(1), session.WithSessionRequestWait(untilGiveUp(t)))
			if err != nil {
				t.Fatalf("open the session registry behind the proxy: %v", err)
			}
			waitForSessions(t, sessions)
			entered := make(chan struct{})
			var mu sync.Mutex
			var msgIDs []string
			fake := clocktest.New(time.Now())
			cfg := harness.config
			cfg.clock, cfg.sessions = fake, sessions
			cfg.forwardRole = func(ctx context.Context, _ string, _ contracts.Envelope, msgID string, _ time.Duration, _ bus.Keep, _ holdBound) (func() (bus.StoredAck, error), error) {
				mu.Lock()
				msgIDs = append(msgIDs, msgID)
				first := len(msgIDs) == 1
				mu.Unlock()
				if !first {
					return func() (bus.StoredAck, error) { return bus.StoredAck{}, nil }, nil
				}
				return func() (bus.StoredAck, error) {
					close(entered)
					<-ctx.Done()
					return bus.StoredAck{}, fmt.Errorf("%w: %w", bus.ErrForwardNotStored, ctx.Err())
				}, nil
			}
			cfg = wireTestRoleForwarder(t, cfg)
			forwarder := cfg.roleForwards
			item, msg := laneMessage(t, role, role)

			coreNATSDeliveryHandler(cfg)(msg)
			testwait.Receive(t, "the forward's wait for its acknowledgement to start", entered)
			read := proxy.Withhold("$JS.API.STREAM.MSG.GET.KV_"+bus.SessionBucket, `"last_by_subj":"`+testnats.KVSubject(bus.SessionBucket, holder)+`"`)
			t.Cleanup(read.Release)
			forwarder.stopHolding()
			left := roleStopWait - roleStopLineReserve
			shareEnds := fake.Now().Add(left - min(roleKeepPublishWindow, left/2))
			forwarder.keepHeldNow()
			testwait.Receive(t, "the end's read of the holder's session record to stand at the proxy", read.Held())
			fake.AwaitArmedAt(t, "the forward once more's share of the stop's deadline", shareEnds)
			if readInTheShare {
				read.Release()
			} else {
				fake.Set(shareEnds)
			}
			forwarder.settled(t)

			logs := harness.logs.String()
			mu.Lock()
			made := slices.Clone(msgIDs)
			mu.Unlock()
			if readInTheShare {
				if len(made) != 2 || made[0] != made[1] {
					t.Fatalf("the lane made the forwards %v, want two under one Nats-Msg-Id: the cut one and its forward once more to the same holder:\n%s", made, logs)
				}
				if got := countLogged(logs, hourForwardLine, item.EventID); got != 1 {
					t.Fatalf("the message was forwarded %d times, want once, by its forward once more:\n%s", got, logs)
				}
				if got := endsOf(logs, item.EventID); got != 0 {
					t.Fatalf("the message ended kept, or as not kept, %d times, want none: its forward once more ended it:\n%s", got, logs)
				}
				noErrorLines(t, logs)
				return
			}
			if len(made) != 1 {
				t.Fatalf("the lane made the forwards %v, want only the one the stop cut: no forward once more once the share ran out:\n%s", made, logs)
			}
			assertStopRuleEnd(t, harness, item, role, roleStopUnknownStatus)
			end := linesIn(logs, roleHeldUnkeptLine, map[string]any{"event_id": item.EventID})[0]
			if cause, _ := end["error"].(string); end["pinned_holder_stands"] != false || !strings.Contains(cause, context.DeadlineExceeded.Error()) {
				t.Fatalf("the stop rule's line is %v, want it to name the holder read that the share's deadline ended:\n%s", end, logs)
			}
			if errorLines := strings.Count(logs, `"level":"ERROR"`); errorLines != 1 {
				t.Fatalf("the stop logged %d lines at ERROR, want the stop rule's one line:\n%s", errorLines, logs)
			}
		})
	}
}
