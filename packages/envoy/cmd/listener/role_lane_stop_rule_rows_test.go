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
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rows of the stop rule: a held message that the listener's stop can neither forward nor keep
// inside the stop's window (roleForwarder.keepBy) ends with one ERROR line that names its event id,
// its message id and its role, and one count on the delivery outcome counter, stop_unstored only
// where every forward and keep of it had an answer that proves no copy was stored - a stream
// refusal other than 10158, a publish that sent nothing, or no responders - and stop_unknown
// otherwise. Only stop_unstored publishes delivery_failed.

// notSentForward is a forward that left nothing on the wire: its connection was not back before
// its window ended (bus.ErrNotSent, the publish's own answer to a wait for a reconnect that ran out).
var notSentForward = fmt.Errorf("%w: bus: %w: %w", bus.ErrNotSent, bus.ErrReconnecting, context.DeadlineExceeded)

// keepNotBackInTime is a keep whose connection does not come back before its window ends: it waits
// for its context and fails, as the stored publish does then (bus.Client.PublishStoredAck), with no
// send made, so nothing answers bus.ErrUnacknowledged.
func keepNotBackInTime(ctx context.Context, _ string, _ contracts.Envelope, _ string, _ bus.Keep) (bus.StoredAck, error) {
	<-ctx.Done()
	return bus.StoredAck{}, fmt.Errorf("bus: %w: %w", bus.ErrReconnecting, ctx.Err())
}

// countingForward is forward with every forward it starts counted on forwards and, once the
// answer to the countedth has come back, answered closed: a row stops the listener between two
// attempts, while no forward is in flight.
func countingForward(forward roleForwardStart, forwards *atomic.Int32, counted int32, answered chan struct{}) roleForwardStart {
	return func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep, bound holdBound) (func() (bus.StoredAck, error), error) {
		n := forwards.Add(1)
		signal := func() {
			if n == counted {
				close(answered)
			}
		}
		wait, err := forward(ctx, subject, item, msgID, timeout, keep, bound)
		if err != nil {
			signal()
			return nil, err
		}
		return func() (bus.StoredAck, error) {
			defer signal()
			return wait()
		}, nil
	}
}

// stopAfterHolds stops forwarder as the listener's shutdown does, once answered is closed: the
// stop, then the release of the held messages to their ends, and returns once every message has
// ended.
func stopAfterHolds(t *testing.T, forwarder *roleForwarder, answered <-chan struct{}) {
	t.Helper()
	testwait.Receive(t, "the answer to the held message's last forward before the stop", answered)
	forwarder.stopHolding()
	forwarder.keepHeldNow()
	forwarder.settled(t)
}

// assertStopRuleEnd fails t unless item, a message of role the lane held at the stop, ended under
// the stop rule once and as want says: one ERROR line that the lane stopped holding it and did not
// keep it, naming its event id, its message id (msg_id, the Nats-Msg-Id its keep went under,
// bus.KeptMsgID) and its role, with want as its delivery_status, and the delivery outcome counter's
// want label at 1 with the stop rule's other label not counted. The message ends nowhere else: no
// forward of it was reported and the role's kept lane holds nothing.
func assertStopRuleEnd(t *testing.T, harness listenerDeliveryHarness, item contracts.Envelope, role, want string) {
	t.Helper()
	logs := harness.logs.String()
	ends := linesIn(logs, roleHeldUnkeptLine, map[string]any{"event_id": item.EventID})
	if len(ends) != 1 {
		t.Fatalf("%d lines end %s under the stop rule, want one:\n%s", len(ends), item.EventID, logs)
	}
	end := ends[0]
	if end["level"] != "ERROR" || end["delivery_status"] != want || end["role"] != role || end["msg_id"] != bus.KeptMsgID(item.DedupeKey, role) || end["reason"] != string(roleKeptAtShutdown) {
		t.Fatalf("the stop rule's line for %s is %v, want it at ERROR naming delivery_status %s, role %s, msg_id %s and reason %s:\n%s",
			item.EventID, end, want, role, bus.KeptMsgID(item.DedupeKey, role), roleKeptAtShutdown, logs)
	}
	other := roleStopUnknownStatus
	if want == roleStopUnknownStatus {
		other = roleStopUnstoredStatus
	}
	body := metricsBody(t, harness)
	if got, others := counterValue(t, body, deliveredSeries(want)), counterValue(t, body, deliveredSeries(other)); got != 1 || others != -1 {
		t.Fatalf("the delivery outcome counter counts %s %d and %s %d (-1: never counted), want 1 and none:\n%s", want, got, other, others, body)
	}
	if forwarded := countLogged(logs, hourForwardLine, item.EventID); forwarded != 0 {
		t.Fatalf("the message ended under the stop rule and was reported forwarded %d times:\n%s", forwarded, logs)
	}
	assertNothingKept(t, harness.client, role)
}

// A held message whose every forward the stream refused - a full stream, which answers 10077
// "maximum bytes exceeded", a refusal that holds the message rather than ends it - and whose keep
// at the stop the same full stream refuses is known unstored: each answer proves the stream stored
// no copy. It ends with the stop rule's one ERROR line, the count stop_unstored and one
// delivery_failed exception, which tells its sender the message is lost. The forwards are the
// listener's own (startRoleForward) to a real stream with a 64 KiB byte limit, and the stop comes
// once two of them were refused.
func TestAHeldMessageTheStreamRefusedAtEachAttemptEndsAtTheStopAsUnstored(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClient(t, bus.WithStreamMaxBytes(fullStreamMaxBytes)))
	const role = "refused-at-each-attempt"
	claimFor(t, harness, role, "ses_refused_at_each_attempt")
	bustest.FillStream(t, harness.client)
	var forwards atomic.Int32
	answered := make(chan struct{})
	cfg := harness.config
	cfg.forwardRole = countingForward(startRoleForward(harness.client, clock.Real()), &forwards, 2, answered)
	cfg = wireTestRoleForwarder(t, cfg)
	probe := exceptionProbe(t, harness.client)
	item, msg := laneMessage(t, role, "refused-at-each-attempt")

	coreNATSDeliveryHandler(cfg)(msg)
	stopAfterHolds(t, cfg.roleForwards, answered)

	held := linesIn(harness.logs.String(), roleHeldLine, map[string]any{"event_id": item.EventID})
	if len(held) != 1 || !strings.Contains(fmt.Sprint(held[0]["error"]), bus.ErrStreamFull.Error()) {
		t.Fatalf("held lines %v, want one naming the full stream:\n%s", held, harness.logs.String())
	}
	assertStopRuleEnd(t, harness, item, role, roleStopUnstoredStatus)
	assertDeliveryException(t, probe, item, "delivery_failed")
	noException(t, probe)
}

// A held message whose every publish sent nothing (bus.ErrNotSent: the connection was not back
// before the window ended) is known unstored too: a publish that left nothing on the wire stored
// nothing. Its forwards answer so, and so does its keep at the stop, whose connection does not
// come back before the stop's deadline. It ends as a message the stream refused at each attempt
// does: one ERROR line, the count stop_unstored and one delivery_failed exception.
func TestAHeldMessageWhosePublishesSentNothingEndsAtTheStopAsUnstored(t *testing.T) {
	t.Parallel()
	t.Run("its connection lost between each forward's wait for it and its publish", connectionLostBeforeEachPublishEndsAtTheStopAsUnstored)
	harness := newListenerDeliveryHarness(t)
	const role = "sent-nothing-at-each-attempt"
	claimFor(t, harness, role, "ses_sent_nothing")
	var forwards atomic.Int32
	answered := make(chan struct{})
	cfg := harness.config
	cfg.forwardRole = countingForward(func(context.Context, string, contracts.Envelope, string, time.Duration, bus.Keep, holdBound) (func() (bus.StoredAck, error), error) {
		return nil, notSentForward
	}, &forwards, 2, answered)
	cfg.keepPublish = keepNotBackInTime
	cfg = wireTestRoleForwarder(t, cfg)
	probe := exceptionProbe(t, harness.client)
	item, msg := laneMessage(t, role, "sent-nothing-at-each-attempt")

	coreNATSDeliveryHandler(cfg)(msg)
	stopAfterHolds(t, cfg.roleForwards, answered)

	assertStopRuleEnd(t, harness, item, role, roleStopUnstoredStatus)
	assertDeliveryException(t, probe, item, "delivery_failed")
	noException(t, probe)
}

// A forward whose connection is lost after the forward's wait for that connection and before its
// publish sends nothing, and the real bus says so: its forward startup answers it as a request
// lost before its send (bus.ErrRequestLostWithConnection, or nats.go's refusal while it
// reconnects), marked bus.ErrNotSent, which proves the stream stored no copy as a forward whose
// connection was not back in time does. The forwards are the listener's own (startRoleForward) on
// a bus client of their own, each of whose confirmed publishes first forces its connection to
// reconnect and waits until the watch of that publish has ended at the loss
// (bus.WithBeforeConfirmedPublish), and the keep at the stop does not come back in time either. The
// message ends as the row above's does: one ERROR line, the count stop_unstored and one
// delivery_failed exception. A message whose every forward the lane read as possibly stored would
// stay pinned to its holder and end as stop_unknown with no exception.
func connectionLostBeforeEachPublishEndsAtTheStopAsUnstored(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role = "lost-before-each-publish"
	claimFor(t, harness, role, "ses_lost_before_each_publish")
	var armed atomic.Bool
	var lostBefore, notLost atomic.Int32
	var dropFailed atomic.Pointer[error]
	var forwards *bus.Client
	forwards = setupPublishTestClient(t, bus.WithBeforeConfirmedPublish(func(requestCtx context.Context) {
		if !armed.Load() {
			return
		}
		if err := forwards.Connection().ForceReconnect(); err != nil {
			dropFailed.CompareAndSwap(nil, &err)
			return
		}
		<-requestCtx.Done()
		if errors.Is(context.Cause(requestCtx), bus.ErrRequestLostWithConnection) {
			lostBefore.Add(1)
		} else {
			notLost.Add(1)
		}
	}))
	var mu sync.Mutex
	var answers []error
	forward := startRoleForward(forwards, clock.Real())
	var attempts atomic.Int32
	answered := make(chan struct{})
	cfg := harness.config
	cfg.forwardRole = countingForward(func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep, bound holdBound) (func() (bus.StoredAck, error), error) {
		wait, err := forward(ctx, subject, item, msgID, timeout, keep, bound)
		mu.Lock()
		answers = append(answers, err)
		mu.Unlock()
		return wait, err
	}, &attempts, 2, answered)
	cfg.keepPublish = keepNotBackInTime
	cfg = wireTestRoleForwarder(t, cfg)
	probe := exceptionProbe(t, harness.client)
	item, msg := laneMessage(t, role, "lost-before-each-publish")

	armed.Store(true)
	coreNATSDeliveryHandler(cfg)(msg)
	stopAfterHolds(t, cfg.roleForwards, answered)

	if err := dropFailed.Load(); err != nil {
		t.Fatalf("force the forwards' connection to reconnect before a publish: %v", *err)
	}
	if lost, other := lostBefore.Load(), notLost.Load(); lost < 2 || other != 0 {
		t.Fatalf("%d forward publishes had their watch end at the connection's loss and %d ended otherwise, want at least two and none", lost, other)
	}
	mu.Lock()
	started := append([]error(nil), answers...)
	mu.Unlock()
	for i, err := range started {
		if err == nil || errors.Is(err, bus.ErrWindowEndedBeforePublish) ||
			!(errors.Is(err, bus.ErrReconnecting) || (errors.Is(err, bus.ErrRequestLostWithConnection) && bus.RequestUnsent(err))) {
			t.Fatalf("forward %d of the message answered %v, want the bus's answer for a connection lost before the publish: nats.go's refusal while it reconnects, or the loss, unsent", i+1, err)
		}
	}
	statuses, exceptions := stopEndsAndExceptions(t, harness, probe, item)
	if len(statuses) != 1 || statuses[0] != roleStopUnstoredStatus || len(exceptions) != 1 || exceptions[0] != "delivery_failed of "+item.EventID {
		t.Fatalf("the message ended under the stop rule as %v and published the delivery exceptions %v, want one end as %s and one delivery_failed of %s:\n%s",
			statuses, exceptions, roleStopUnstoredStatus, item.EventID, harness.logs.String())
	}
	assertStopRuleEnd(t, harness, item, role, roleStopUnstoredStatus)
	noException(t, probe)
}

// stopEndsAndExceptions is the delivery_status of each line that ends item under the stop rule,
// and each delivery exception probe heard before a marker published after the stop, as its reason
// and the event id it names, for a row whose failure names both. probe is on the connection the
// lane publishes its exceptions on (exceptionProbe), so the marker comes after every exception the
// stop published (nothingHeardBefore).
func stopEndsAndExceptions(t *testing.T, harness listenerDeliveryHarness, probe *natsgo.Subscription, item contracts.Envelope) (statuses, exceptions []string) {
	t.Helper()
	for _, end := range linesIn(harness.logs.String(), roleHeldUnkeptLine, map[string]any{"event_id": item.EventID}) {
		statuses = append(statuses, fmt.Sprint(end["delivery_status"]))
	}
	token := "the stop's marker for " + item.EventID
	marker := &natsgo.Msg{Sub: probe, Reply: markerSubject(probe.Subject)}
	if err := marker.Respond([]byte(token)); err != nil {
		t.Fatalf("publish the marker to %s: %v", marker.Reply, err)
	}
	for {
		heard, err := probe.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("the marker published to %s after the stop did not reach the probe of %s: %v", marker.Reply, probe.Subject, err)
		}
		if heard.Subject == marker.Reply && string(heard.Data) == token {
			return statuses, exceptions
		}
		var exception contracts.Envelope
		var payload struct {
			Reason  string `json:"reason"`
			EventID string `json:"event_id"`
		}
		if json.Unmarshal(heard.Data, &exception) != nil || json.Unmarshal([]byte(exception.Payload), &payload) != nil {
			exceptions = append(exceptions, "an exception that does not decode: "+string(heard.Data))
			continue
		}
		exceptions = append(exceptions, payload.Reason+" of "+payload.EventID)
	}
}

// A clustered stream changing its leader answers a forward no responders: the server writes that
// 503 only when no subscription took the publish, so no stream stored the forward
// (forwardProvesNoCopy), and the lane holds the message for another attempt. A held message whose
// every forward was answered so, and whose keep at the stop no stream answered either
// (nats.ErrNoStreamResponse, nats.go's answer once its retries of no responders run out), is known
// unstored: it ends with the stop rule's one ERROR line, the count stop_unstored and not
// stop_unknown, and one delivery_failed exception, which tells its sender the message is lost.
func TestAHeldMessageAnsweredNoRespondersAtEachAttemptEndsAtTheStopAsUnstored(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role = "no-responders-at-each-attempt"
	claimFor(t, harness, role, "ses_no_responders")
	noResponders := fmt.Errorf("%w: %w", bus.ErrForwardNotStored, natsgo.ErrNoResponders)
	var forwards atomic.Int32
	answered := make(chan struct{})
	cfg := harness.config
	cfg.forwardRole = countingForward(func(context.Context, string, contracts.Envelope, string, time.Duration, bus.Keep, holdBound) (func() (bus.StoredAck, error), error) {
		return func() (bus.StoredAck, error) { return bus.StoredAck{}, noResponders }, nil
	}, &forwards, 2, answered)
	cfg.keepPublish = func(context.Context, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error) {
		return bus.StoredAck{}, natsgo.ErrNoStreamResponse
	}
	cfg = wireTestRoleForwarder(t, cfg)
	probe := exceptionProbe(t, harness.client)
	item, msg := laneMessage(t, role, "no-responders-at-each-attempt")

	coreNATSDeliveryHandler(cfg)(msg)
	stopAfterHolds(t, cfg.roleForwards, answered)

	held := linesIn(harness.logs.String(), roleHeldLine, map[string]any{"event_id": item.EventID})
	if len(held) != 1 || !strings.Contains(fmt.Sprint(held[0]["error"]), natsgo.ErrNoResponders.Error()) {
		t.Fatalf("held lines %v, want one naming no responders:\n%s", held, harness.logs.String())
	}
	assertStopRuleEnd(t, harness, item, role, roleStopUnstoredStatus)
	assertDeliveryException(t, probe, item, "delivery_failed")
	noException(t, probe)
}

// A held message a forward of which had an outcome the listener never learned - the stream did not
// answer its flush in its window, so it may have stored the copy - is not known unstored, whatever
// its keep at the stop meets: here the full stream refuses that keep. It ends with the stop rule's
// one ERROR line and the count stop_unknown, and publishes no exception at all: a delivery_failed
// would tell its sender a message is lost that its holder may read.
func TestAHeldMessageWhoseForwardOutcomeIsUnknownEndsAtTheStopAsUnknown(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClient(t, bus.WithStreamMaxBytes(fullStreamMaxBytes)))
	const role = "forward-outcome-unknown"
	claimFor(t, harness, role, "ses_forward_outcome_unknown")
	var forwards atomic.Int32
	answered := make(chan struct{})
	cfg := harness.config
	cfg.forwardRole = countingForward(inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
		return stalledForward
	}), &forwards, 1, answered)
	cfg = wireTestRoleForwarder(t, cfg)
	probe := exceptionProbe(t, harness.client)
	item, msg := laneMessage(t, role, "forward-outcome-unknown")

	coreNATSDeliveryHandler(cfg)(msg)
	testwait.Receive(t, "the answer to the message's first forward", answered)
	bustest.FillStream(t, harness.client)
	cfg.roleForwards.stopHolding()
	cfg.roleForwards.keepHeldNow()
	cfg.roleForwards.settled(t)

	assertStopRuleEnd(t, harness, item, role, roleStopUnknownStatus)
	noException(t, probe)
}

// A keep that went out and was not acknowledged (bus.ErrUnacknowledged) may have stored the
// message on its role's kept lane, so a held message one of whose keeps was answered so is not
// known unstored: it ends with the stop rule's one ERROR line and the count stop_unknown, and no
// exception. The answer counts wherever the keep was made: at the stop, after forwards that sent
// nothing, and before it, while a role nobody claims held the message on its keeps, where the
// stop's own keep then sends nothing - an answer that alone would prove no copy. The message logs
// one ERROR line for its hold, over the three attempts the row lets the lane make before the stop,
// and one for its end at the stop, the stop rule's: a keep's own failure line adds none.
func TestAHeldMessageWhoseKeepOutcomeIsUnknownEndsAtTheStopAsUnknown(t *testing.T) {
	t.Parallel()
	unacknowledged := fmt.Errorf("%w: %w", bus.ErrUnacknowledged, context.DeadlineExceeded)
	for _, row := range []struct {
		name    string
		claimed bool
	}{
		{"the keep at the stop", true},
		{"a keep before the stop", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			role := "keep-outcome-unknown-claimed"
			if !row.claimed {
				role = "keep-outcome-unknown-unclaimed"
			}
			if row.claimed {
				claimFor(t, harness, role, "ses_keep_outcome_unknown")
			}
			var keeps atomic.Int32
			var stopped atomic.Bool
			answered := make(chan struct{})
			cfg := harness.config
			if row.claimed {
				// The role's live holder is forwarded each attempt, which sends nothing; the one
				// keep is the stop's, and nothing acknowledges it.
				var forwards atomic.Int32
				cfg.forwardRole = countingForward(func(context.Context, string, contracts.Envelope, string, time.Duration, bus.Keep, holdBound) (func() (bus.StoredAck, error), error) {
					return nil, notSentForward
				}, &forwards, 3, answered)
				cfg.keepPublish = func(context.Context, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error) {
					return bus.StoredAck{}, unacknowledged
				}
			} else {
				// Nobody claims the role, so each attempt keeps the message, and nothing
				// acknowledges those keeps; the stop's keep sends nothing.
				cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
					if stopped.Load() {
						return keepNotBackInTime(ctx, subject, item, msgID, keep)
					}
					if keeps.Add(1) == 3 {
						defer close(answered)
					}
					return bus.StoredAck{}, unacknowledged
				}
			}
			cfg = wireTestRoleForwarder(t, cfg)
			probe := exceptionProbe(t, harness.client)
			item, msg := laneMessage(t, role, "keep-outcome-unknown")

			coreNATSDeliveryHandler(cfg)(msg)
			testwait.Receive(t, "the answer to the held message's third attempt before the stop", answered)
			stopped.Store(true)
			stoppedAt := len(harness.logs.String())
			cfg.roleForwards.stopHolding()
			cfg.roleForwards.keepHeldNow()
			cfg.roleForwards.settled(t)

			assertStopRuleEnd(t, harness, item, role, roleStopUnknownStatus)
			logs := harness.logs.String()
			held, ended := errorLinesOf(logs[:stoppedAt], item.EventID), errorLinesOf(logs[stoppedAt:], item.EventID)
			if len(held) != 1 || held[0]["msg"] != roleHeldLine || len(ended) != 1 || ended[0]["msg"] != roleHeldUnkeptLine {
				t.Fatalf("ERROR lines for %s: %v before the stop and %v after it, want the first hold's alone and the stop rule's alone:\n%s", item.EventID, held, ended, logs)
			}
			noException(t, probe)
		})
	}
}

// errorLinesOf is every JSON record at ERROR of logs that names eventID.
func errorLinesOf(logs, eventID string) []map[string]any {
	var found []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(logs), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil && record["level"] == "ERROR" && record["event_id"] == eventID {
			found = append(found, record)
		}
	}
	return found
}

// A clustered stream's 10158 - an earlier publish under the same Nats-Msg-Id is still in process
// (bus.ErrDuplicateInProcess) - proves nothing about a copy: that earlier publish may yet be stored.
// So a held message whose forward met it, or whose keep at the stop met it until the stop's
// deadline, after forwards that sent nothing, ends with the stop rule's one ERROR line and the
// count stop_unknown, and no exception.
func TestAHeldMessageWhoseForwardIsStillInProcessEndsAtTheStopAsUnknown(t *testing.T) {
	t.Parallel()
	t.Run("keep_in_process_across_reconnect", keepInProcessAcrossReconnectEndsAtTheStopAsUnknown)
	inProcess := fmt.Errorf("%w: %w", bus.ErrDuplicateInProcess,
		&natsgo.APIError{Code: 400, ErrorCode: 10158, Description: "duplicate message id is in process"})
	for _, row := range []struct {
		name    string
		forward error
		keep    error
	}{
		{"the forward", fmt.Errorf("%w: %w", bus.ErrForwardNotStored, inProcess), nil},
		{"the keep at the stop", notSentForward, inProcess},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarnessOn(t, setupPublishTestClient(t, bus.WithStreamMaxBytes(fullStreamMaxBytes)))
			role := "still-in-process"
			claimFor(t, harness, role, "ses_still_in_process")
			var forwards atomic.Int32
			answered := make(chan struct{})
			cfg := harness.config
			cfg.forwardRole = countingForward(func(context.Context, string, contracts.Envelope, string, time.Duration, bus.Keep, holdBound) (func() (bus.StoredAck, error), error) {
				if row.keep == nil {
					return func() (bus.StoredAck, error) { return bus.StoredAck{}, row.forward }, nil
				}
				return nil, row.forward
			}, &forwards, 2, answered)
			if row.keep != nil {
				cfg.keepPublish = func(context.Context, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error) {
					return bus.StoredAck{}, row.keep
				}
			}
			cfg = wireTestRoleForwarder(t, cfg)
			probe := exceptionProbe(t, harness.client)
			item, msg := laneMessage(t, role, "still-in-process")

			coreNATSDeliveryHandler(cfg)(msg)
			testwait.Receive(t, "the answer to the held message's last forward before the stop", answered)
			if row.keep == nil {
				bustest.FillStream(t, harness.client)
			}
			cfg.roleForwards.stopHolding()
			cfg.roleForwards.keepHeldNow()
			cfg.roleForwards.settled(t)

			assertStopRuleEnd(t, harness, item, role, roleStopUnknownStatus)
			noException(t, probe)
		})
	}
}

// A keep at the stop whose first send the stream refuses as still in process (10158), whose second
// send the loss of its connection leaves unsent, and whose third send, made once the connection is
// back (bus.Reconnected), the stream refuses as full has met an earlier publish under its id that
// may yet be stored, the reconnect between notwithstanding: the message ends with the stop rule's
// one ERROR line and the count stop_unknown, and no exception. Its forward before the stop sent
// nothing, so the keep's answers alone decide the count. The second send is a real publish on a bus
// client of its own that reaches the hub through a hold (testnats.ReplyHold), which cuts the
// connection after the first refusal and refuses every reconnect until the second send has
// answered; the publish is marked as made under the role's guard (bus.WithLockHeld), so it answers
// the cut at once, unsent, rather than wait for the connection and send again itself. The two
// refusals are the test's stand-ins for the stream's answers. The keep's pause after the refusal
// (inProcessPause) and the stop's deadline run on a clock the row moves (cfg.clock), so the cut
// comes before the second send and the reconnect before the deadline, however slow the machine is.
func keepInProcessAcrossReconnectEndsAtTheStopAsUnknown(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role = "keep-in-process-across-reconnect"
	claimFor(t, harness, role, "ses_keep_in_process_across_reconnect")
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	keeps := setupPublishTestClientOn(t, hold.URL())
	inProcess := fmt.Errorf("%w: %w", bus.ErrDuplicateInProcess,
		&natsgo.APIError{Code: 400, ErrorCode: 10158, Description: "duplicate message id is in process"})
	full := fmt.Errorf("%w: maximum bytes exceeded", bus.ErrStreamFull)
	var mu sync.Mutex
	var ids []string
	lost := make(chan error, 1)
	var forwards atomic.Int32
	answered := make(chan struct{})
	clk := clocktest.New(time.Now())
	cfg := harness.config
	cfg.clock = clk
	cfg.forwardRole = countingForward(func(context.Context, string, contracts.Envelope, string, time.Duration, bus.Keep, holdBound) (func() (bus.StoredAck, error), error) {
		return nil, notSentForward
	}, &forwards, 1, answered)
	cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
		mu.Lock()
		ids = append(ids, msgID)
		sends := len(ids)
		mu.Unlock()
		switch sends {
		case 1:
			return bus.StoredAck{}, inProcess
		case 2:
			ack, err := keeps.PublishStoredAckKeptFor(bus.WithLockHeld(ctx), subject, item, msgID, keep)
			lost <- err
			return ack, err
		}
		return bus.StoredAck{}, full
	}
	cfg = wireTestRoleForwarder(t, cfg)
	probe := exceptionProbe(t, harness.client)
	item, msg := laneMessage(t, role, "keep-in-process-across-reconnect")

	coreNATSDeliveryHandler(cfg)(msg)
	testwait.Receive(t, "the answer to the held message's forward before the stop", answered)
	cfg.roleForwards.stopHolding()
	cfg.roleForwards.keepHeldNow()
	clk.AwaitArmedAt(t, "the keep's pause after the stream refused its first send as in process", clk.Now().Add(inProcessPause))
	cutMainConnection(t, hold, keeps)
	clk.Advance(inProcessPause)
	if loss := testwait.Receive(t, "the keep's second send, made with its connection cut", lost); !errors.Is(loss, bus.ErrRequestLostWithConnection) || !bus.RequestUnsent(loss) {
		t.Fatalf("the keep's second send answered %v, want the connection's loss, unsent", loss)
	}
	hold.Restore()
	cfg.roleForwards.settled(t)

	mu.Lock()
	sent := slices.Clone(ids)
	mu.Unlock()
	if first := bus.KeptMsgID(item.DedupeKey, role); len(sent) != 3 || sent[0] != first || sent[1] != first || sent[2] != first {
		t.Fatalf("the keep at the stop sent under %q, want three sends under %s: the refused one, the unsent one and the one after the reconnect", sent, first)
	}
	statuses, exceptions := stopEndsAndExceptions(t, harness, probe, item)
	if len(statuses) != 1 || statuses[0] != roleStopUnknownStatus || len(exceptions) != 0 {
		t.Fatalf("the message ended under the stop rule as %v and published the delivery exceptions %v, want one end as %s and no exception:\n%s",
			statuses, exceptions, roleStopUnknownStatus, harness.logs.String())
	}
	assertStopRuleEnd(t, harness, item, role, roleStopUnknownStatus)
	noException(t, probe)
}
