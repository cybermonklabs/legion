package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dedupe"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
)

func ledgerTestMessage(t *testing.T, conn *natsgo.Conn, data []byte) (*natsgo.Msg, func(t *testing.T) string) {
	t.Helper()
	inbox := natsgo.NewInbox()
	sub, err := conn.SubscribeSync(inbox)
	if err != nil {
		t.Fatalf("subscribe the settlement inbox: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	var stored struct {
		Topic string `json:"topic"`
	}
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatalf("read the topic of the message handed to the durable: %v", err)
	}
	return &natsgo.Msg{Subject: stored.Topic, Data: data, Reply: inbox, Sub: sub}, func(t *testing.T) string {
		t.Helper()
		settlement, err := sub.NextMsg(5 * time.Second)
		if err != nil {
			t.Fatalf("read the message's settlement: %v", err)
		}
		return string(settlement.Data)
	}
}

func nakDelay(t *testing.T, settlement string) time.Duration {
	t.Helper()
	body, ok := strings.CutPrefix(settlement, "-NAK ")
	if !ok {
		t.Fatalf("settlement = %q, want a NAK with a delay", settlement)
	}
	var delay struct {
		Delay int64 `json:"delay"`
	}
	if err := json.Unmarshal([]byte(body), &delay); err != nil {
		t.Fatalf("decode the NAK %q: %v", settlement, err)
	}
	return time.Duration(delay.Delay)
}

// Two pods of one machine share the delivery ledger: pod A forwards a role message to its
// holder and records the pair delivered, and pod B, given the same message on its own role
// lane, finds that record and forwards nothing. The role-lane forward is the one delivery this
// listener makes itself, so it is the one the ledger keeps a delivered record for, and this is
// what keeps a holder from being sent the same role message twice by two pods of one machine.
func TestAPodTakingOverDoesNotForwardARoleMessageTheOldPodDelivered(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role, holder = "takeover-forward", "ses_takeover_holder"
	if err := harness.sessions.Put(holder, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register the holder: %v", err)
	}
	if _, _, err := harness.registry.SetRole(holder, "test-machine", role, false); err != nil {
		t.Fatalf("claim the role: %v", err)
	}
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "ledger-takeover-"+id.New())
	item.Payload = `{"type":"worker-queued"}`
	data := marshalListenerEnvelope(t, item)

	forwardOn := func(cfg listenerDeliveryHandlerConfig, forwards *int) listenerDeliveryHandlerConfig {
		cfg.forwardRole = inlineForward(func(subject string, item contracts.Envelope, msgID string, timeout time.Duration) error {
			*forwards++
			forward, err := harness.client.StartRequestStoredTo(subject, item, msgID, timeout, bus.Keep{})
			if err != nil {
				return err
			}
			_, err = forward.Wait()
			return err
		})
		return wireTestRoleForwarder(t, cfg)
	}

	var podAForwards int
	podA := forwardOn(harness.config, &podAForwards)
	coreNATSDeliveryHandler(podA)(&natsgo.Msg{Subject: item.Topic, Data: data})
	podA.roleForwards.settled(t)
	if podAForwards != 1 {
		t.Fatalf("pod A forwarded %d times, want 1", podAForwards)
	}
	if !ledgerDelivered(t, harness.config, bus.MsgIDKey(item).String(), holder) {
		t.Fatal("pod A's forward left no delivered record in the machine's ledger")
	}

	podBConfig := harness.config
	podBConfig.ledger = testDeliveryLedger(t, harness.client.Conn, "test-machine", "boot-pod-b")
	var podBForwards int
	podB := forwardOn(podBConfig, &podBForwards)
	coreNATSDeliveryHandler(podB)(&natsgo.Msg{Subject: item.Topic, Data: data})
	podB.roleForwards.settled(t)
	if podBForwards != 0 {
		t.Fatalf("pod B forwarded the role message %d times, want none: pod A's delivered record is the machine's", podBForwards)
	}
	if logs := harness.logs.String(); !strings.Contains(logs, `"msg":"listener role dedupe skip"`) {
		t.Fatalf("pod B logged no dedupe skip:\n%s", logs)
	}
}

// A pod that finds another pod's attempt younger than one message's handling limit and its
// margin cannot tell whether that pod is still delivering, so the durable lane NAKs the message
// until the attempt is old enough to take over, and nothing is reported meanwhile.
func TestADurableMessageAnotherPodIsAttemptingIsRetriedOnceItCanBeTakenOver(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const topic = "notifications.github.owner.repo.issue.8"
	harness.registerFanoutTarget(t, "ses_deferred", topic, nil)
	probe := exceptionProbe(t, harness.client)
	item := listenerTestEnvelope(topic, "ledger-deferred")
	item.Payload = `{"delivery":{"mode":"btw"}}`

	podA := testDeliveryLedger(t, harness.client.Conn, "test-machine", "boot-pod-a")
	if attempt, err := podA.Attempt(bus.MsgIDKey(item).String(), "ses_deferred"); err != nil || attempt.Verdict != dedupe.Proceed {
		t.Fatalf("pod A's attempt = %v, %v; want it to proceed", attempt.Verdict, err)
	}

	msg, settlement := ledgerTestMessage(t, harness.client.Conn, marshalListenerEnvelope(t, item))
	harness.handler(msg)
	takeover := 5*time.Second + ledgerTakeoverMargin
	if delay := nakDelay(t, settlement(t)); delay > takeover || delay < takeover-5*time.Second {
		t.Fatalf("NAK delay = %s, want about %s, until pod A's attempt is %s old", delay, takeover, takeover)
	}
	noException(t, probe)
}

type unavailableLedger struct{}

var errLedgerDown = errors.New("nats: timeout")

func (unavailableLedger) Attempt(string, string, ...dedupe.Forward) (dedupe.Attempt, error) {
	return dedupe.Attempt{}, errLedgerDown
}

// Record and Clear of an attempt that holds nothing touch no bucket, as dedupe.KV's do; Keep
// touches no bucket at all.
func (unavailableLedger) Record(attempt dedupe.Attempt, _ ...dedupe.Forward) error {
	return heldOnly(attempt)
}
func (unavailableLedger) Clear(attempt dedupe.Attempt) error { return heldOnly(attempt) }
func (unavailableLedger) Keep(dedupe.Attempt)                {}
func (unavailableLedger) RecordForward(string, string, dedupe.Forward) error {
	return errLedgerDown
}

func heldOnly(attempt dedupe.Attempt) error {
	if attempt.Verdict != dedupe.Proceed {
		return nil
	}
	return errLedgerDown
}

// A ledger that cannot be read leaves the durable lane unable to tell a repeat from a first
// delivery, so it retries the message after the usual 30 s rather than risk reporting twice, and
// says so at WARN.
func TestAnUnavailableLedgerRetriesTheDurableLane(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const topic = "notifications.github.owner.repo.issue.9"
	harness.registerFanoutTarget(t, "ses_unavailable", topic, nil)
	probe := exceptionProbe(t, harness.client)
	cfg := harness.config
	cfg.ledger = unavailableLedger{}
	item := listenerTestEnvelope(topic, "ledger-unavailable")
	item.Payload = `{"delivery":{"mode":"btw"}}`

	msg, settlement := ledgerTestMessage(t, harness.client.Conn, marshalListenerEnvelope(t, item))
	jetStreamDeliveryHandler(cfg)(context.Background(), msg)
	if delay := nakDelay(t, settlement(t)); delay != durableRetryDelay {
		t.Fatalf("durable NAK delay = %s, want %s", delay, durableRetryDelay)
	}
	noException(t, probe)
	if logs := harness.logs.String(); !strings.Contains(logs, `"msg":"`+ledgerUnavailableLine+`"`) {
		t.Fatalf("no %q WARN:\n%s", ledgerUnavailableLine, logs)
	}
}

// TestAFanoutRefusalIsReportedAtTheStreamsLastDeliveryWhateverTheLedgerAnswers: the fan-out
// reports its own refusal of a recipient nothing else reaches with a delivery_failed exception,
// and asks the delivery ledger first (fanoutDelivery). Below the stream's last delivery a ledger
// that cannot be read, or another pod's attempt that may still be reporting the refusal, sends the
// message back for a later delivery, which reports it. The stream's last delivery
// (consumerMaxDeliver) has no later delivery: the server sends the message no more, so a message
// sent back there ended with no exception and no line. It is reported there instead, under no
// attempt of this listener's: the exception is published, and the same exception from the other
// pod carries the same id (deliveryExceptionID), which the stream stores once. Another pod's
// attempt is left standing for that pod to settle.
//
// Each row hands one message to the durable lane's handler as JetStream delivers it, its delivery
// count in its metadata, for a recipient on no delivery path whose entry does not advertise the
// message's delivery mode (registerFanoutTarget). Each last-delivery row fails on a listener that
// sends the message back at its last delivery: the settlement is then a NAK where the row wants
// the acknowledgement, and no exception is published. The controls are the delivery before the
// last, which still sends the message back.
func TestAFanoutRefusalIsReportedAtTheStreamsLastDeliveryWhateverTheLedgerAnswers(t *testing.T) {
	t.Parallel()
	type rig struct {
		harness   listenerDeliveryHarness
		cfg       listenerDeliveryHandlerConfig
		sessionID string
		item      contracts.Envelope
		probe     <-chan *natsgo.Msg
	}
	newRig := func(t *testing.T, unreadable bool) *rig {
		t.Helper()
		harness := newListenerDeliveryHarness(t)
		r := &rig{harness: harness, cfg: harness.config, sessionID: "ses_fanout_last_" + id.New()}
		if unreadable {
			r.cfg.ledger = unavailableLedger{}
		}
		topic := "notifications.github.acme.fanout-last-" + id.New() + ".mention"
		harness.registerFanoutTarget(t, r.sessionID, topic, nil)
		testwait.Eventually(t, "the seeded entry of "+r.sessionID+" to be readable", func() bool {
			_, err := harness.sessions.Get(r.sessionID)
			return err == nil
		})
		r.item = listenerTestEnvelope(topic, "fanout-last-"+id.New())
		r.item.Payload = `{"delivery":{"mode":"btw"}}`
		r.probe = subscribeExceptionFrames(t, harness.client, bus.ExceptionTopicPrefix+">")
		return r
	}
	deliver := func(t *testing.T, r *rig, delivered uint64) string {
		t.Helper()
		msg, settlement := ledgerTestMessage(t, r.harness.client.Conn, marshalListenerEnvelope(t, r.item))
		listenerDeliveryHandler(r.cfg)(deliveryMessage{frame: checkedStoredFrame(t, msg.Subject, msg.Data), mode: durableDelivery, msg: msg, ctx: context.Background(),
			metadata: &natsgo.MsgMetadata{NumDelivered: delivered, Sequence: natsgo.SequencePair{Stream: 1, Consumer: delivered}}})
		return settlement(t)
	}
	anotherPodIsReporting := func(t *testing.T, r *rig) {
		t.Helper()
		podA := testDeliveryLedger(t, r.harness.client.Conn, "test-machine", "boot-pod-a")
		if attempt, err := podA.Attempt(bus.MsgIDKey(r.item).String(), r.sessionID); err != nil || attempt.Verdict != dedupe.Proceed {
			t.Fatalf("pod A's attempt = %v, %v; want it to proceed", attempt.Verdict, err)
		}
		if verdict := ledgerVerdict(t, r.cfg, bus.MsgIDKey(r.item).String(), r.sessionID); verdict != dedupe.Deferred {
			t.Fatalf("the listener's delivery ledger answers %s for pod A's attempt, want %s", verdict, dedupe.Deferred)
		}
	}
	reported := func(t *testing.T, r *rig, settlement string) {
		t.Helper()
		if settlement != "+ACK" {
			t.Fatalf("the handler settled the last delivery with %q, want its acknowledgement: the server delivers the message no more", settlement)
		}
		requireFanoutException(t, exceptionFramesThroughMarker(t, r.harness.client, r.probe, r.item.Topic), r.item, r.sessionID)
	}

	t.Run("another pod's attempt at the last delivery: the exception is published", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, false)
		anotherPodIsReporting(t, r)
		reported(t, r, deliver(t, r, consumerMaxDeliver))
		if lines := linesIn(r.harness.logs.String(), lastDeliveryDecidesLine, map[string]any{"session_id": r.sessionID, "ledger": dedupe.Deferred.String(), "level": "WARN"}); len(lines) != 1 {
			t.Errorf("want one WARN %q naming %s and the other pod's attempt, got %v", lastDeliveryDecidesLine, r.sessionID, lines)
		}
		if verdict := ledgerVerdict(t, r.cfg, bus.MsgIDKey(r.item).String(), r.sessionID); verdict != dedupe.Deferred {
			t.Errorf("the delivery ledger holds %s for %s after the last delivery, want pod A's attempt still standing (%s): the listener reports under no attempt of its own", verdict, r.sessionID, dedupe.Deferred)
		}
	})
	t.Run("a ledger that cannot be read at the last delivery: the exception is published", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, true)
		reported(t, r, deliver(t, r, consumerMaxDeliver))
		if lines := linesIn(r.harness.logs.String(), ledgerUnavailableLine, map[string]any{"session_id": r.sessionID, "retry": false, "last_delivery": true}); len(lines) != 1 {
			t.Errorf("want one %q line naming %s with no retry at the last delivery, got %v", ledgerUnavailableLine, r.sessionID, lines)
		}
	})

	t.Run("control: another pod's attempt at an earlier delivery is deferred to", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, false)
		anotherPodIsReporting(t, r)
		if delay := nakDelay(t, deliver(t, r, consumerMaxDeliver-1)); delay <= 0 || delay > 5*time.Second+ledgerTakeoverMargin {
			t.Fatalf("NAK delay = %s, want one until pod A's attempt can be taken over", delay)
		}
		if got := exceptionFramesThroughMarker(t, r.harness.client, r.probe, r.item.Topic); len(got) != 0 {
			t.Fatalf("the exception lane carried %d exceptions while pod A's attempt stands, want none", len(got))
		}
	})
	t.Run("control: a ledger that cannot be read at an earlier delivery is retried", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, true)
		if delay := nakDelay(t, deliver(t, r, consumerMaxDeliver-1)); delay != durableRetryDelay {
			t.Fatalf("NAK delay = %s, want %s", delay, durableRetryDelay)
		}
		if got := exceptionFramesThroughMarker(t, r.harness.client, r.probe, r.item.Topic); len(got) != 0 {
			t.Fatalf("the exception lane carried %d exceptions while the ledger cannot be read, want none", len(got))
		}
	})
}

// A ledger that cannot be read on the role lane, which retries nothing, leaves the lane to forward
// without it (ledgerAttempt): the role message reaches its holder, the stream stores it on the
// holder's agent subject, and one WARN says the ledger was not read. A lane that dropped the
// message instead would drop every role message for as long as the ledger is down.
func TestAnUnavailableLedgerLetsTheRoleLaneForwardToTheHolder(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role, holder = "ledger-unavailable", "ses_ledger_unavailable_holder"
	claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
	probe := exceptionProbe(t, harness.client)
	cfg := harness.config
	cfg.ledger = unavailableLedger{}
	cfg = wireTestRoleForwarder(t, cfg)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "ledger-unavailable-"+id.New())
	item.Payload = `{"type":"worker-queued"}`

	coreNATSDeliveryHandler(cfg)(&natsgo.Msg{Subject: item.Topic, Data: marshalListenerEnvelope(t, item)})
	cfg.roleForwards.settled(t)
	subject := contracts.LegacyAgentSubject(holder)
	stored, err := harness.client.JS().GetLastMsg(bus.Stream, subject)
	if err != nil {
		t.Fatalf("role message %s on %s was dropped while the ledger was down: nothing stored for its holder on %s: %v\n%s", item.EventID, item.Topic, subject, err, harness.logs.String())
	}
	var forwarded contracts.Envelope
	if err := json.Unmarshal(stored.Data, &forwarded); err != nil {
		t.Fatalf("decode the stored forward %s: %v", stored.Data, err)
	}
	if forwarded.EventID != item.EventID || forwarded.Topic != item.Topic || forwarded.DedupeKey != roleForwardDedupePrefix+item.DedupeKey {
		t.Fatalf("the stream holds event %s topic %s dedupe key %s on %s, want role message %s on %s under %s",
			forwarded.EventID, forwarded.Topic, forwarded.DedupeKey, subject, item.EventID, item.Topic, roleForwardDedupePrefix+item.DedupeKey)
	}
	if count := storedForwards(t, harness.client, subject); count != 1 {
		t.Fatalf("the stream holds %d messages on %s, want the one forward", count, subject)
	}
	logs := harness.logs.String()
	if got := strings.Count(logs, `"msg":"listener role forwarded"`); got != 1 {
		t.Fatalf("logged %d role forwards, want 1:\n%s", got, logs)
	}
	if got := strings.Count(logs, `"msg":"`+ledgerUnavailableLine+`"`); got != 1 {
		t.Fatalf("logged %d %q WARNs, want 1:\n%s", got, ledgerUnavailableLine, logs)
	}
	noException(t, probe)
}

type unwritableLedger struct{ dedupe.Ledger }

func (unwritableLedger) Record(dedupe.Attempt, ...dedupe.Forward) error { return errLedgerDown }

func (unwritableLedger) RecordForward(string, string, dedupe.Forward) error { return errLedgerDown }

func TestARoleForwardWhoseDeliveredRecordCouldNotBeWrittenLogsOneWarn(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role, holder = "ledger-unwritable", "ses_ledger_unwritable_holder"
	claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
	cfg := harness.config
	cfg.ledger = unwritableLedger{Ledger: dedupe.NewMemory(testLedgerTakeoverAfter)}
	cfg = wireTestRoleForwarder(t, cfg)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "ledger-unwritable-"+id.New())
	item.Payload = `{"type":"worker-queued"}`

	coreNATSDeliveryHandler(cfg)(&natsgo.Msg{Subject: item.Topic, Data: marshalListenerEnvelope(t, item)})
	cfg.roleForwards.settled(t)
	if count := storedForwards(t, harness.client, contracts.LegacyAgentSubject(holder)); count != 1 {
		t.Fatalf("UNKNOWN: the stream holds %d messages for the holder, want the one forward", count)
	}
	logs := harness.logs.String()
	if got := strings.Count(logs, `"operation":"record"`); got != 1 {
		t.Fatalf("UNKNOWN: logged %d failed records of the forward's attempt, want 1:\n%s", got, logs)
	}
	if got := strings.Count(logs, `"msg":"`+ledgerUnavailableLine+`"`); got != 1 {
		t.Fatalf("logged %d %q WARNs for one forward whose delivered record could not be written, want 1:\n%s", got, ledgerUnavailableLine, logs)
	}
}

// A role message another pod of the machine is attempting for its holder, an attempt younger than
// its takeover age whose forward may still land, is skipped on the role lane, which retries nothing
// (ledgerAttempt): a forward from this pod as well would send the holder a second copy. Nothing is
// stored on the holder's agent subject, one role dedupe skip names the deferral, and no exception
// is published.
func TestARoleMessageAnotherPodIsAttemptingIsSkippedOnTheRoleLane(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role, holder = "ledger-deferred", "ses_ledger_deferred_holder"
	claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
	probe := exceptionProbe(t, harness.client)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "ledger-deferred-"+id.New())
	item.Payload = `{"type":"worker-queued"}`

	podA := testDeliveryLedger(t, harness.client.Conn, "test-machine", "boot-pod-a")
	if attempt, err := podA.Attempt(bus.MsgIDKey(item).String(), holder); err != nil || attempt.Verdict != dedupe.Proceed {
		t.Fatalf("pod A's attempt = %v, %v; want it to proceed", attempt.Verdict, err)
	}

	coreNATSDeliveryHandler(harness.config)(&natsgo.Msg{Subject: item.Topic, Data: marshalListenerEnvelope(t, item)})
	harness.config.roleForwards.settled(t)
	subject := contracts.LegacyAgentSubject(holder)
	stored, err := harness.client.JS().GetLastMsg(bus.Stream, subject)
	if err == nil {
		t.Fatalf("this pod forwarded role message %s to %s while pod A's attempt at it may still land: the stream holds %s on %s", item.EventID, holder, stored.Data, subject)
	}
	if !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("read the holder's agent subject %s: %v", subject, err)
	}
	var skips []string
	for _, line := range strings.Split(harness.logs.String(), "\n") {
		if strings.Contains(line, `"msg":"listener role dedupe skip"`) {
			skips = append(skips, line)
		}
	}
	deferred := `"ledger":"` + dedupe.Deferred.String() + `"`
	if len(skips) != 1 || !strings.Contains(skips[0], deferred) || !strings.Contains(skips[0], `"delivery_status":"deferred"`) {
		t.Fatalf("logged %d role dedupe skips %q, want one carrying %s and delivery_status deferred", len(skips), skips, deferred)
	}
	noException(t, probe)
}

type failingOnceLedger struct {
	dedupe.Ledger
	failed atomic.Bool
}

func (l *failingOnceLedger) Attempt(dedupeKey, sessionID string, intended ...dedupe.Forward) (dedupe.Attempt, error) {
	if l.failed.CompareAndSwap(false, true) {
		return dedupe.Attempt{}, errLedgerDown
	}
	return l.Ledger.Attempt(dedupeKey, sessionID, intended...)
}

// A durable message whose ledger call failed while the ledger's connection was reconnecting is
// asked about again once the connection is back, and judged then, rather than NAKed for 30 s:
// a short drop of the link otherwise held every message in flight for half a minute. A connection
// that does not come back within the wait still retries the message after the 30 s.
func TestALedgerCallThatFailedInAReconnectIsMadeAgainOnceTheConnectionIsBack(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const topic = "notifications.github.owner.repo.issue.10"
	harness.registerFanoutTarget(t, "ses_reconnect", topic, nil)
	probe := exceptionProbe(t, harness.client)
	cfg := harness.config
	cfg.ledger = &failingOnceLedger{Ledger: testDeliveryLedger(t, harness.client.Conn, "test-machine", "boot-reconnect")}
	var waits atomic.Int32
	cfg.ledgerReconnected = func(context.Context) bool { waits.Add(1); return true }

	refused := listenerTestEnvelope(topic, "ledger-reconnect")
	refused.Payload = `{"delivery":{"mode":"btw"}}`
	msg, settlement := ledgerTestMessage(t, harness.client.Conn, marshalListenerEnvelope(t, refused))
	jetStreamDeliveryHandler(cfg)(context.Background(), msg)
	if got := settlement(t); got != "+ACK" {
		t.Fatalf("settlement = %q, want the refusal reported and the message acked", got)
	}
	assertDeliveryException(t, probe, refused, "delivery_failed")
	if got := waits.Load(); got != 1 {
		t.Fatalf("the durable lane waited for the ledger's connection %d times, want 1", got)
	}
	if logs := harness.logs.String(); strings.Contains(logs, ledgerUnavailableLine) {
		t.Fatalf("a ledger call that answered on its retry logged %q:\n%s", ledgerUnavailableLine, logs)
	}

	cfg.ledger = unavailableLedger{}
	cfg.ledgerReconnected = func(context.Context) bool { waits.Add(1); return false }
	stillDown := listenerTestEnvelope(topic, "ledger-still-down")
	stillDown.Payload = `{"delivery":{"mode":"btw"}}`
	msg, settlement = ledgerTestMessage(t, harness.client.Conn, marshalListenerEnvelope(t, stillDown))
	jetStreamDeliveryHandler(cfg)(context.Background(), msg)
	if delay := nakDelay(t, settlement(t)); delay != durableRetryDelay {
		t.Fatalf("NAK delay with the connection still down = %s, want %s", delay, durableRetryDelay)
	}
	noException(t, probe)
}

// A message on the agent subject of a session this listener hands nothing to - one whose own
// consumer relays the message, and one another listener owns - is settled before the delivery
// ledger is asked (agentSubjectDelivery), so it costs no ledger write, no wait for the ledger's
// connection and no 30 s retry however down the ledger is: a NAK here would hold back, for a
// copy this listener handed to nobody, a message the relay or the other listener delivers. The
// durable acknowledges both before it decodes them while its cached copies of the two
// registries are current (durableNeedsDelivery), so the row hands each to the delivery path
// itself, as the durable does when a copy trails the bucket that path reads.
func TestAnAgentMessageThisListenerHandsToNobodyIsAckedWithoutAskingTheLedger(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	cfg := harness.config
	cfg.ledger = unavailableLedger{}
	var waits atomic.Int32
	cfg.ledgerReconnected = func(context.Context) bool { waits.Add(1); return false }
	recipients := []struct{ sessionID, machineID string }{
		{"ses_relayed", "test-machine"},
		{"ses_elsewhere", "other-machine"},
	}
	for _, recipient := range recipients {
		if _, err := harness.registry.Upsert(store.Interest{SessionID: recipient.sessionID, MachineID: recipient.machineID}, []string{contracts.LegacyAgentSubject(recipient.sessionID)}); err != nil {
			t.Fatalf("register %s's stored subscription: %v", recipient.sessionID, err)
		}
		if err := harness.sessions.Put(recipient.sessionID, session.SessionEntry{SelfSubscribed: true, MachineID: recipient.machineID, Delivery: session.DeliveryConsumer, Epoch: "e"}); err != nil {
			t.Fatalf("register %s on consumer delivery: %v", recipient.sessionID, err)
		}
	}
	deliver := listenerDeliveryHandler(cfg)
	for _, recipient := range recipients {
		item := listenerTestEnvelope(contracts.LegacyAgentSubject(recipient.sessionID), "unasked-"+recipient.sessionID)
		msg, settlement := ledgerTestMessage(t, harness.client.Conn, marshalListenerEnvelope(t, item))
		warned := strings.Count(harness.logs.String(), ledgerUnavailableLine)
		deliver(deliveryMessage{frame: checkedStoredFrame(t, msg.Subject, msg.Data), mode: durableDelivery, msg: msg, ctx: context.Background()})
		if got := settlement(t); got != "+ACK" {
			t.Errorf("%s: settlement = %q, want an ack with no %s retry", recipient.sessionID, got, durableRetryDelay)
		}
		if got := waits.Swap(0); got != 0 {
			t.Errorf("%s: the durable lane waited for the ledger's connection %d times, want none", recipient.sessionID, got)
		}
		if got := strings.Count(harness.logs.String(), ledgerUnavailableLine) - warned; got != 0 {
			t.Errorf("%s: a message this listener hands to nobody asked the ledger, logging %d %q WARNs", recipient.sessionID, got, ledgerUnavailableLine)
		}
	}
	if body := deliveredMetrics(t, harness); !strings.Contains(body, `test_messages_delivered{delivery_status="skipped"} 1`) {
		t.Fatalf("delivery metrics %s, want the relayed session's delivery skipped once", body)
	}
}

func TestADeliveryExceptionsIDIsItsEventRecipientAndReason(t *testing.T) {
	t.Parallel()
	id := deliveryExceptionID("evt-1", "ses_a", "no_holder")
	if id != deliveryExceptionID("evt-1", "ses_a", "no_holder") {
		t.Fatal("one event, recipient and reason gave two exception ids")
	}
	if len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" {
		t.Fatalf("exception id = %q, want 32 hex", id)
	}
	for _, other := range []string{
		deliveryExceptionID("evt-1", "ses_a", "delivery_failed"),
		deliveryExceptionID("evt-2", "ses_a", "no_holder"),
		deliveryExceptionID("evt-1", "ses_b", "no_holder"),
		deliveryExceptionID("evt-1ses_a", "", "no_holder"),
	} {
		if other == id {
			t.Fatalf("another event, recipient or reason gave the same exception id %q", id)
		}
	}
}

// A delivery exception raised again - by a redelivery that ends the same way, on this pod or on the
// pod that takes the machine's durable over - is the one report: deliveryExceptionEnvelope gives it
// the same id, deliveryExceptionID of the event, the recipient and the reason, and storeException
// stores a team topic's exception lane under the Nats-Msg-Id of that id's dedupe key
// (bus.KeyedMsgID), so the stream holds one copy. The report of another event to the same
// recipient for the same reason is a report of its own, which the stream stores beside it, so the
// one copy is the repeat the stream took as a duplicate, not a lane it holds nothing of. No message
// on an agent subject raises an exception (agentSubjectDelivery), so the lane is a team topic's.
// The take-over across two pods is TestTwoPodsReportARedeliveredTeamExceptionOnceUnderOneID
// (multiprocess_state_test.go).
func TestARepeatedDeliveryExceptionCarriesOneIDAndIsStoredOnce(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const recipient, reason = "ses_refused", "delivery_failed"
	topic := "notifications.team.repeated-exception-" + id.New()
	exceptionTopic := bus.ExceptionTopicPrefix + topic
	probe, err := harness.client.Conn.SubscribeSync(exceptionTopic)
	if err != nil {
		t.Fatalf("subscribe exception probe: %v", err)
	}
	t.Cleanup(func() { _ = probe.Unsubscribe() })
	if err := harness.client.Conn.Flush(); err != nil {
		t.Fatalf("flush exception probe: %v", err)
	}

	item := listenerTestEnvelope(topic, "team.repeated-exception."+id.New())
	another := listenerTestEnvelope(topic, "team.repeated-exception."+id.New())
	for _, report := range []contracts.Envelope{item, item, another} {
		if err := publishTestException(harness.client, report, reason, recipient); err != nil {
			t.Fatalf("publish the delivery exception of %s: %v", report.EventID, err)
		}
	}
	first := assertDeliveryException(t, probe, item, reason)
	second := assertDeliveryException(t, probe, item, reason)
	other := assertDeliveryException(t, probe, another, reason)
	if first.EventID != second.EventID || first.DedupeKey != second.DedupeKey {
		t.Fatalf("the two exceptions carry ids %q and %q, keys %q and %q; want one", first.EventID, second.EventID, first.DedupeKey, second.DedupeKey)
	}
	if want := deliveryExceptionID(item.EventID, recipient, reason); first.EventID != want || first.DedupeKey != bus.DeliveryExceptionDedupePrefix+want {
		t.Fatalf("exception id %q key %q, want %q", first.EventID, first.DedupeKey, want)
	}
	if other.EventID == first.EventID {
		t.Fatalf("the exceptions of %s and %s carry one id %q, want one each", item.EventID, another.EventID, first.EventID)
	}
	held := storedEnvelopes(t, harness.client, exceptionTopic)
	if got := copiesOf(held, first.EventID); got != 1 {
		t.Fatalf("the stream holds %d copies of the exception %s on %s, want 1", got, first.EventID, exceptionTopic)
	}
	if got := copiesOf(held, other.EventID); got != 1 || len(held) != 2 {
		t.Fatalf("the stream holds %d exceptions on %s, %d of them %s's; want 2, one of each event", len(held), exceptionTopic, got, another.EventID)
	}
}
