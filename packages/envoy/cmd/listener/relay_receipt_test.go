package main

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// newReceiptRelayRig is a relay rig (newRelayRigUnowned) whose relays publish Envoy's reports to a
// sender through seam, where seam is not nil (countingPublish), set before the binding starts the
// first relay.
func newReceiptRelayRig(t *testing.T, seam func(next func(context.Context, string, contracts.Envelope, string) error) func(context.Context, string, contracts.Envelope, string) error) *relayRig {
	t.Helper()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	if seam != nil {
		rig.relays.cfg.publishDeadLetter = seam(rig.relays.cfg.publishDeadLetter)
	}
	rig.relays.setOwned(true)
	return rig
}

// storeOwed stores item on sessionID's agent subject with header, as the publish route or a kept
// lane's walk forwards a role message to the role's holder (owedFrame), once sessionID holds the
// role the item is of, so the relay sends the frame to the session rather than copy it to the
// role's next holder (takeOverFrame); it returns the frame's stream sequence.
func storeOwed(t *testing.T, rig *relayRig, sessionID string, item contracts.Envelope, header natsgo.Header) uint64 {
	t.Helper()
	if role, ok := strings.CutPrefix(item.Topic, contracts.RoleTopicPrefix); ok {
		if _, _, err := rig.harness.registry.SetRole(sessionID, rig.harness.config.machineID, role, false); err != nil {
			t.Fatalf("claim %s for %s: %v", role, sessionID, err)
		}
	}
	ack, err := rig.harness.client.JS().PublishMsg(&natsgo.Msg{Subject: contracts.LegacyAgentSubject(sessionID), Data: marshalListenerEnvelope(t, item), Header: header})
	if err != nil {
		t.Fatalf("store the frame of %s on %s's agent subject: %v", item.EventID, sessionID, err)
	}
	return ack.Sequence
}

// requireReceipt fails t unless the daemon's report subject (receiptReports) holds exactly one
// message, Envoy's receipt id of item, which names holder and role and carries the sender's key,
// and the daemon's agent subject holds none: a receipt goes on the report subject
// (bus.LegionReportSubject), which a shared listener writes for every project, an edge listener
// only for the projects it serves, and no session.
func requireReceipt(t *testing.T, rig *relayRig, item contracts.Envelope, id, key, holder, role string) {
	t.Helper()
	if onAgent := sentTo(t, rig.harness.client, receiptDaemon); len(onAgent) != 0 {
		t.Fatalf("the daemon's agent subject holds %+v, want nothing: its receipts go on its report subject", onAgent)
	}
	sent := reportsOn(t, rig.harness.client, receiptReports)
	if len(sent) != 1 {
		t.Fatalf("the daemon's report subject %s holds %+v, want the one receipt", receiptReports, sent)
	}
	receipt := sent[0]
	if receipt.Source != "envoy" || receipt.DedupeKey != id || receipt.SourceEventID != item.EventID || receipt.SourceDedupeKey != key || receipt.SourceSession != "" || receipt.Topic != receiptReports {
		t.Fatalf("the receipt is %+v, want one from envoy on %s under %s naming event %s and the sender's key %s, with no source session", receipt, receiptReports, id, item.EventID, key)
	}
	if !strings.Contains(receipt.Payload, "Session "+holder+", which holds role "+role) || !strings.Contains(receipt.Payload, "Envoy stored the message for session "+holder+" at ") {
		t.Fatalf("the receipt's text %q names neither the session that took the message and its role, nor when the stream stored it for that session", receipt.Payload)
	}
}

func TestADoneForARetainedProbeSendsTheRoleReceipt(t *testing.T) {
	t.Parallel()
	const holder, role, key = "ses_relay_receipt_probe", "relay-receipt-probe", "legion-outbox:26"
	rig, fake := newRelayRigUnownedOnFakeClock(t)
	rig.relays.setOwned(true)
	session := startSessionStandIn(t, rig.url, holder, nil)
	rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
	item, header, id := owedFrame(role, receiptDaemon, holder, key, true)
	seq := storeOwed(t, rig, holder, item, header)
	requireFrames(t, session.receive(t, 1), item)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, holder)
	expireReceiptWait(t, fake)
	backoff := fake.Now().Add(relayPauseFirst)
	fake.AwaitArmedAt(t, "the paused relay's first probe", backoff)
	fake.Set(backoff)
	probe := session.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{probe}, item)
	if reports := reportsOn(t, rig.harness.client, receiptReports); len(reports) != 0 {
		t.Fatalf("the daemon holds %+v before the session answered the probe, want nothing", reports)
	}
	session.reply(probe, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, holder, seq)
	requireReceipt(t, rig, item, id, key, holder, role)
}

func TestARetainedProbeWaitsForTheReceiptRetryDelayBeforeRewind(t *testing.T) {
	t.Parallel()
	checkRetainedProbeReceiptRetry(t, 0)
}

func TestARetainedProbeWaitsForTheFullReceiptRetryDelayAfterNAK(t *testing.T) {
	t.Parallel()
	checkRetainedProbeReceiptRetry(t, 300*time.Millisecond)
}

// heldReceiptNAK delays one consumer answer without replacing the actual NATS send.
type heldReceiptNAK struct {
	bus.SessionAcker
	entered chan<- time.Duration
	resume  <-chan struct{}
	sent    chan<- error
}

func (a heldReceiptNAK) NakWithDelay(delay time.Duration) error {
	select {
	case a.entered <- delay:
	default:
	}
	<-a.resume
	err := a.SessionAcker.NakWithDelay(delay)
	select {
	case a.sent <- err:
	default:
	}
	return err
}

func checkRetainedProbeReceiptRetry(t *testing.T, nakLag time.Duration) {
	const holder, role, key = "ses_relay_probe_retry", "relay-probe-retry", "legion-outbox:27"
	const firstDelay = 137 * time.Millisecond
	var calls atomic.Int32
	rig, fake := newRelayRigUnownedOnFakeClock(t)
	rig.relays.nakDelay = firstDelay
	rig.relays.cfg.publishDeadLetter = countingPublish(&calls, 1)(rig.relays.cfg.publishDeadLetter)
	rig.relays.setOwned(true)
	session := startSessionStandIn(t, rig.url, holder, nil)
	rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
	item, header, id := owedFrame(role, receiptDaemon, holder, key, true)
	seq := storeOwed(t, rig, holder, item, header)
	original := session.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{original}, item)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, holder)
	expireReceiptWait(t, fake)
	backoff := fake.Now().Add(relayPauseFirst)
	fake.AwaitArmedAt(t, "the paused relay's first probe", backoff)
	var entered chan time.Duration
	var sent chan error
	var release func()
	if nakLag > 0 {
		entered = make(chan time.Duration, 1)
		sent = make(chan error, 1)
		resume := make(chan struct{})
		release = sync.OnceFunc(func() { close(resume) })
		t.Cleanup(release)
		withHeldRelayFrame(t, rig, original, func(frame *relayFrame) {
			frame.acker = heldReceiptNAK{SessionAcker: frame.acker, entered: entered, resume: resume, sent: sent}
		})
	}
	fake.Set(backoff)
	probe := session.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{probe}, item)
	if probe.seq != seq || probe.msg.Reply != original.msg.Reply {
		t.Fatalf("want the retained probe of sequence %d on %s, got %d on %s", seq, original.msg.Reply, probe.seq, probe.msg.Reply)
	}

	ctx := testwait.Context(t)
	before, err := rig.consumers.Info(ctx, holder)
	if err != nil {
		t.Fatal(err)
	}
	retryAt := fake.Now().Add(firstDelay)
	session.reply(probe, bus.RelayReplyDone)
	requirePending := func() {
		t.Helper()
		after, err := rig.consumers.Info(ctx, holder)
		if err != nil {
			t.Fatalf("read the pending consumer before the receipt retry delay elapsed: %v", err)
		}
		if after.Name != before.Name || !after.Created.Equal(before.Created) || after.NumAckPending != 1 {
			t.Fatalf("the relay rewound or acknowledged the probe before the receipt's %s retry delay: consumer %s (%s) became %s (%s), %d pending",
				firstDelay, before.Name, before.Created, after.Name, after.Created, after.NumAckPending)
		}
	}
	if entered != nil {
		delay := testwait.Receive(t, "the retained receipt's NAK to reach the held acker", entered)
		if attempts := calls.Load(); attempts != 1 || delay != firstDelay {
			t.Fatalf("the held acker got a %s NAK after %d receipt attempts, want %s after one failed receipt", delay, attempts, firstDelay)
		}
		// Spend longer than the retry delay before letting this same NAK reach NATS.
		fake.Advance(nakLag)
		requirePending()
		retryAt = fake.Now().Add(firstDelay)
		release()
		if err := testwait.Receive(t, "the retained receipt's actual NATS NAK to return", sent); err != nil {
			t.Fatalf("send the retained receipt's NAK: %v", err)
		}
	}
	testwait.Until(t, "the failed receipt's retry delay to guard the rewind", func() ([]time.Time, bool) {
		requirePending()
		armed := fake.Armed()
		return armed, calls.Load() == 1 && slices.ContainsFunc(armed, retryAt.Equal)
	})
	fake.Set(retryAt.Add(-time.Nanosecond))
	requirePending()
	requireRelayStillPaused(t, fake, retryAt, session)

	fake.Set(retryAt)
	retry := session.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{retry}, item)
	if retry.seq != seq || retry.msg.Reply == probe.msg.Reply {
		t.Fatalf("want a fresh delivery of sequence %d after rewind, got %d on %s", seq, retry.seq, retry.msg.Reply)
	}
	if reports := reportsOn(t, rig.harness.client, receiptReports); len(reports) != 0 {
		t.Fatalf("the daemon holds %+v before the session answered the retry, want nothing", reports)
	}
	session.reply(retry, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, holder, seq)
	requireReceipt(t, rig, item, id, key, holder, role)
}

// TestARelaySendsTheReceiptAFrameOwesWhenItsSessionAnswersDone: a frame that owes its sender a
// receipt (a Legion daemon's role message, owedFrame) sends it when the session answers the frame
// done to the relay that sent it, and only then: the relay publishes the receipt on the sender's
// agent subject before it acknowledges the frame (settleOwedReceipt). A session that answers late
// still sends it, at its done, however long after the store. A receipt the stream refused for now
// has the frame sent to the session again, whose second done sends the receipt under the same id.
// The controls: a sender that is not one subject token is told nothing, and logged at ERROR; a
// frame that owes no receipt sends none; and a frame too large to relay, which the relay sends as a
// notice in its place (sendFrame), sends none at the session's done to the notice.
func TestARelaySendsTheReceiptAFrameOwesWhenItsSessionAnswersDone(t *testing.T) {
	t.Parallel()
	t.Run("a frame its session answers done sends one receipt", func(t *testing.T) {
		t.Parallel()
		rig := newReceiptRelayRig(t, nil)
		const holder, role, key = "ses_relay_receipt_done", "relay-receipt-done", "legion-outbox:21"
		standIn := startSessionStandIn(t, rig.url, holder, answerDone)
		rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
		item, header, id := owedFrame(role, receiptDaemon, holder, key, true)
		seq := storeOwed(t, rig, holder, item, header)
		requireFrames(t, standIn.receive(t, 1), item)
		awaitAcked(t, rig.consumers, holder, seq)
		requireReceipt(t, rig, item, id, key, holder, role)
		if lines := deliveryRecords(t, rig.harness.logs.String(), receiptStoredLog); len(lines) != 1 || lines[0].Level != "INFO" {
			t.Fatalf("the listener logged %+v for the receipt, want one INFO line", lines)
		}
	})
	t.Run("a session that answers done late sends the receipt at its done", func(t *testing.T) {
		t.Parallel()
		rig := newReceiptRelayRig(t, nil)
		const holder, role, key = "ses_relay_receipt_late", "relay-receipt-late", "legion-outbox:22"
		// A nil answer leaves the stand-in silent, so the frame waits for the row's own reply.
		standIn := startSessionStandIn(t, rig.url, holder, nil)
		rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
		item, header, id := owedFrame(role, receiptDaemon, holder, key, true)
		seq := storeOwed(t, rig, holder, item, header)
		stored, err := rig.harness.client.JS().GetMsg(bus.Stream, seq)
		if err != nil {
			t.Fatalf("read the frame's store time at %d: %v", seq, err)
		}
		frame := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{frame}, item)
		standIn.reply(frame, bus.RelayReplyReceived)
		// The done comes a whole second after the stream stored the frame, on the relay's own
		// clock, so a receipt dated by the store and one dated by the done differ in both its
		// issued_at and the second its text names.
		late := stored.Time.Add(time.Second)
		testwait.Until(t, "a second to pass since the frame's store", func() (string, bool) {
			return time.Now().UTC().Format(time.RFC3339Nano), time.Now().After(late)
		})
		if sent := reportsOn(t, rig.harness.client, receiptReports); len(sent) != 0 {
			t.Fatalf("the daemon holds %+v before the session answered done, want nothing", sent)
		}
		doneAt := time.Now()
		standIn.reply(frame, bus.RelayReplyDone)
		awaitAcked(t, rig.consumers, holder, seq)
		requireReceipt(t, rig, item, id, key, holder, role)
		receipt := reportsOn(t, rig.harness.client, receiptReports)[0]
		if receipt.IssuedAt < doneAt.UnixMilli() {
			t.Fatalf("the receipt's issued_at %d is before the session's done at %d, a second after the store at %d: it names the store, not the done",
				receipt.IssuedAt, doneAt.UnixMilli(), stored.Time.UnixMilli())
		}
		if took := "took the message by " + time.UnixMilli(receipt.IssuedAt).UTC().Format(time.RFC3339); !strings.Contains(receipt.Payload, took) {
			t.Fatalf("the receipt's text %q does not name the done, %q", receipt.Payload, took)
		}
	})
	t.Run("a receipt the stream refused for now is sent at the session's next done", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		rig := newReceiptRelayRig(t, countingPublish(&calls, 1))
		const holder, role, key = "ses_relay_receipt_again", "relay-receipt-again", "legion-outbox:23"
		standIn := startSessionStandIn(t, rig.url, holder, answerDone)
		rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
		item, header, id := owedFrame(role, receiptDaemon, holder, key, true)
		seq := storeOwed(t, rig, holder, item, header)
		for i, frame := range standIn.receive(t, 2) {
			if frame.item.EventID != item.EventID || frame.seq != seq {
				t.Fatalf("delivery %d to the session is %s at %d, want the frame %s at %d sent again", i+1, frame.item.EventID, frame.seq, item.EventID, seq)
			}
		}
		awaitAcked(t, rig.consumers, holder, seq)
		if got := calls.Load(); got != 2 {
			t.Fatalf("the receipt was published %d times, want 2: the one the stream refused and the one at the next done", got)
		}
		requireReceipt(t, rig, item, id, key, holder, role)
	})
	t.Run("control: a sender that is not one subject token is told nothing", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		rig := newReceiptRelayRig(t, countingPublish(&calls, 0))
		const holder, role, key, sender = "ses_relay_receipt_dotted", "relay-receipt-dotted", "legion-outbox:24", "ses.not-one-token"
		standIn := startSessionStandIn(t, rig.url, holder, answerDone)
		rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
		item, header, _ := owedFrame(role, sender, holder, key, true)
		seq := storeOwed(t, rig, holder, item, header)
		requireFrames(t, standIn.receive(t, 1), item)
		awaitAcked(t, rig.consumers, holder, seq)
		if got := calls.Load(); got != 0 {
			t.Fatalf("the receipt was published %d times, want none: its sender names another session's subject", got)
		}
		if lines := deliveryRecords(t, rig.harness.logs.String(), receiptRefusedLog); len(lines) != 1 || lines[0].Level != "ERROR" {
			t.Fatalf("the listener logged %+v for the refused receipt, want one ERROR line", lines)
		}
	})
	t.Run("control: a frame that owes no receipt sends none", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		rig := newReceiptRelayRig(t, countingPublish(&calls, 0))
		const holder, role, key, sender = "ses_relay_receipt_unasked", "relay-receipt-unasked", "legion-outbox:25", "ses_relay_receipt_agent"
		standIn := startSessionStandIn(t, rig.url, holder, answerDone)
		rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
		item, header, _ := owedFrame(role, sender, holder, key, false)
		seq := storeOwed(t, rig, holder, item, header)
		requireFrames(t, standIn.receive(t, 1), item)
		awaitAcked(t, rig.consumers, holder, seq)
		if got := calls.Load(); got != 0 {
			t.Fatalf("a report was published %d times for a frame that owes no receipt, want none", got)
		}
	})
	t.Run("control: a frame too large to relay sends none", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		rig := newReceiptRelayRig(t, countingPublish(&calls, 0))
		const holder = "ses_relay_receipt_large"
		standIn := startSessionStandIn(t, rig.url, holder, answerDone)
		rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
		// The stored message fits the server's max payload, and its frame, the same bytes with
		// the relay's headers in place of these short ones, does not (publishTooLargeNotice).
		header := natsgo.Header{}
		header.Set(receiptsWire, "true")
		header.Set(receiptIDWire, "envoy.receipt.r.m")
		header.Set(receiptKeyWire, "k")
		header.Set(receiptRoleWire, "r")
		headerBytes := len("NATS/1.0\r\n") + len("\r\n")
		for name, values := range header {
			headerBytes += len(name) + len(": ") + len(values[0]) + len("\r\n")
		}
		limit := int(rig.harness.client.Conn.MaxPayload())
		large := listenerTestEnvelope(contracts.RoleTopicPrefix+"r", "publish.k")
		large.SourceSession = receiptDaemon
		large.Payload = `{"pad":""}`
		pad := limit - headerBytes - 16 - len(marshalListenerEnvelope(t, large))
		large.Payload = `{"pad":"` + strings.Repeat("p", pad) + `"}`
		largeSeq := storeOwed(t, rig, holder, large, header)
		marker, markerSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(holder))
		frames := standIn.receive(t, 2)
		var notice relayTooLargePayload
		if err := json.Unmarshal([]byte(frames[0].item.Payload), &notice); err != nil || frames[0].item.Source != "envoy" ||
			notice.Reason != relayTooLargeReason || notice.EventID != large.EventID || frames[0].seq != largeSeq {
			t.Fatalf("the session was sent %.300s from %s at sequence %d first, want envoy's notice of %s at %d",
				frames[0].item.Payload, frames[0].item.Source, frames[0].seq, large.EventID, largeSeq)
		}
		requireFrames(t, frames[1:], marker)
		awaitAcked(t, rig.consumers, holder, markerSeq)
		if markerSeq <= largeSeq {
			t.Fatalf("the marker is at %d, not after the large frame at %d", markerSeq, largeSeq)
		}
		if warnings := edgeSessionLogLines(rig.harness.logs.String(), "WARN", relayTooLargeLine, holder); len(warnings) != 1 {
			t.Fatalf("the relay wrote %+v, want one WARN %q: the frame was to be too large to relay", warnings, relayTooLargeLine)
		}
		if got := calls.Load(); got != 0 {
			t.Fatalf("the receipt was published %d times for a message the session was sent only a notice of, want none", got)
		}
	})
}

// TestADoneAnswerForAWithheldFrameSendsNoReceipt: an edge listener's relay socket answers a frame
// it withholds from its session done with the Envoy-Relay-Withheld header (relaySocket.withhold),
// so the relay acknowledges it, as a relay of every release does, and sends it no receipt: the
// session never received the message. The control is the same frame answered done with no
// header, as the session's client answers a frame it wrote, which sends one receipt. Each row sends
// the answer the socket sends, on the frame's reply subject.
func TestADoneAnswerForAWithheldFrameSendsNoReceipt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		withheld bool
	}{
		{"case: a done for a frame the socket withheld", true},
		{"control: a done for a frame the session took", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			rig := newReceiptRelayRig(t, countingPublish(&calls, 0))
			holder := "ses_relay_receipt_withheld_" + map[bool]string{true: "case", false: "control"}[row.withheld]
			standIn := startSessionStandIn(t, rig.url, holder, nil)
			rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
			item, header, id := owedFrame("relay-receipt-withheld", receiptDaemon, holder, "legion-outbox:26", true)
			seq := storeOwed(t, rig, holder, item, header)
			frame := standIn.receive(t, 1)[0]
			done := natsgo.NewMsg(frame.msg.Reply)
			done.Data = []byte(bus.RelayReplyDone)
			if row.withheld {
				done.Header.Set(relayHeaderAnswer, relayAnswerWithheld)
				done.Header.Set(relayHeaderAnswerReason, withheldProjectNotHeld)
				done.Header.Set(relayHeaderWithheld, "true")
			}
			if err := standIn.conn.PublishMsg(done); err != nil {
				t.Fatalf("answer the frame done: %v", err)
			}
			awaitAcked(t, rig.consumers, holder, seq)
			if row.withheld {
				if got := calls.Load(); got != 0 {
					t.Fatalf("the relay published %d receipts for a frame the socket withheld, want none", got)
				}
				return
			}
			requireReceipt(t, rig, item, id, "legion-outbox:26", holder, "relay-receipt-withheld")
		})
	}
}

// A real edge relay socket's answer to a role message it withholds from its session carries both
// marks the relay reads (relaySocket.withhold): Envoy-Relay-Answer, withheld, with the verdict's
// reason, for which the relay counts one refusal under that reason and no receipt or completion
// (relayAnswerOf), and, on a done, Envoy-Relay-Withheld, for which it acknowledges the message and
// sends its sender no receipt (owesReceipt), since the session never received it.
func TestAWithheldRoleMessageCountsItsRefusalAndSendsNoReceipt(t *testing.T) {
	t.Parallel()
	const holder, role, key = "ses_withheld_receipt", "withheld-receipt", "legion-outbox:32"
	rig := startOutcomeRig(t)
	session := startSessionStandIn(t, rig.url, holder, nil)
	rig.register(t, holder)
	rig.awaitStarted(t, holder)
	item, header, _ := owedFrame(role, receiptDaemon, holder, key, true)
	seq := storeOwed(t, rig.relayRig, holder, item, header)
	frame := session.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, item)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): 1})
	answers := make(chan *natsgo.Msg, 4)
	watcher := testnats.Connect(t, rig.url)
	if _, err := watcher.ChanSubscribe(frame.msg.Reply, answers); err != nil {
		t.Fatalf("subscribe the frame's receipt subject: %v", err)
	}
	if err := watcher.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}

	socketOver(t, rig.relayRig, holder, []string{"PRIV"}).withhold(frame.msg, frame.msg.Header.Get(bus.RelayHeaderSubject), frameDrops(withheldProjectNotHeld), nil)
	answer := testwait.Receive(t, "the socket's answer to the withheld frame", answers)
	awaitAcked(t, rig.consumers, holder, seq)
	// The relay counts the answer before it acknowledges the message, and sends an owed receipt
	// before it acknowledges it (settleOwedReceipt), so both are settled once the ack is seen.
	requireCounts(t, rig.met, outcomeCounts{
		outcomeSeries(outcomeRefused): 1, refusalSeries(withheldProjectNotHeld): 1,
		outcomeSeries(outcomeReceived): 0, outcomeSeries(outcomeDone): 0,
	})
	if sent := append(sentTo(t, rig.harness.client, receiptDaemon), reportsOn(t, rig.harness.client, receiptReports)...); len(sent) != 0 {
		t.Fatalf("the daemon received %+v, want no receipt for a message its session never received", sent)
	}
	if string(answer.Data) != bus.RelayReplyDone || answer.Header.Get(relayHeaderAnswer) != relayAnswerWithheld ||
		answer.Header.Get(relayHeaderAnswerReason) != withheldProjectNotHeld || answer.Header.Get(relayHeaderWithheld) != "true" {
		t.Fatalf("the socket answered %q with headers %v, want done with %s: %s, %s: %s and %s: true", answer.Data, answer.Header,
			relayHeaderAnswer, relayAnswerWithheld, relayHeaderAnswerReason, withheldProjectNotHeld, relayHeaderWithheld)
	}
}

func TestADoneDuringTheProbesClaimReadKeepsTheReceiptRetry(t *testing.T) {
	t.Parallel()
	const holder, next, role, key = "ses_probe_claim", "ses_probe_next", "probe-claim", "legion-outbox:28"
	var calls atomic.Int32
	rig, fake := newRelayRigUnownedOnFakeClock(t)
	rig.relays.cfg.publishDeadLetter = countingPublish(&calls, 1)(rig.relays.cfg.publishDeadLetter)
	rig.relays.setOwned(true)
	session := startSessionStandIn(t, rig.url, holder, nil)
	rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
	item, header, id := owedFrame(role, receiptDaemon, holder, key, true)
	seq := storeOwed(t, rig, holder, item, header)
	original := session.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{original}, item)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, holder)
	expireReceiptWait(t, fake)
	backoff := fake.Now().Add(relayPauseFirst)
	fake.AwaitArmedAt(t, "the paused relay's first probe", backoff)

	reading, resume := make(chan struct{}), make(chan struct{})
	block := sync.OnceFunc(func() {
		close(reading)
		<-resume
	})
	release := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(release)
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayClaimRead: func(string) error {
		block()
		return nil
	}})
	fake.Set(backoff)
	testwait.Receive(t, "the probe to reach the role claim read", reading)
	claim := func(sessionID string) {
		t.Helper()
		if _, _, err := rig.harness.registry.SetRole(sessionID, rig.harness.config.machineID, role, false); err != nil {
			t.Fatal(err)
		}
		if got, err := rig.harness.registry.RoleHolder(role); err != nil || got != sessionID {
			t.Fatalf("%s is held by %q (%v), want %s", role, got, err, sessionID)
		}
	}
	claim(next)
	before := rig.sessionConsumer(t, holder)
	var run *relayRun
	withHeldRelayFrame(t, rig, original, func(frame *relayFrame) { run = frame.run })
	session.reply(original, bus.RelayReplyDone)
	testwait.Eventually(t, "the relay to accept the original done during the claim read", run.answered.Load)
	release()

	testwait.Until(t, "the accepted done to attempt its receipt", func() (int32, bool) {
		n := calls.Load()
		if copies := copiesOf(storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role)), item.EventID); copies != 0 {
			t.Fatalf("takeover copied the frame %d times after the relay accepted done; the receipt retry still needs that delivery", copies)
		}
		return n, n == 1
	})
	retryAt := fake.Now().Add(relayNakDelay)
	fake.AwaitArmedAt(t, "the failed receipt's retry delay", retryAt)
	after := rig.sessionConsumer(t, holder)
	requireSameConsumer(t, "the failed receipt", before, after)
	if after.NumAckPending != 1 || after.AckFloor.Stream >= seq {
		t.Fatalf("the failed receipt lost sequence %d: %d pending, floor %d", seq, after.NumAckPending, after.AckFloor.Stream)
	}
	claim(holder)
	fake.Set(retryAt)
	retry := session.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{retry}, item)
	session.reply(retry, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, holder, seq)
	requireReceipt(t, rig, item, id, key, holder, role)
}

func TestARetainedProbePublishesItsReceiptWithinTheIncarnationReadBudget(t *testing.T) {
	t.Parallel()
	const holder, role, key = "ses_probe_budget", "probe-budget", "legion-outbox:29"
	rig, fake := newRelayRigUnownedOnFakeClock(t)
	publishing := make(chan context.Context, 1)
	publish := rig.relays.cfg.publishDeadLetter
	var calls atomic.Int32
	rig.relays.cfg.publishDeadLetter = func(ctx context.Context, subject string, item contracts.Envelope, id string) error {
		if calls.Add(1) == 1 {
			publishing <- ctx
			select {
			case <-ctx.Done():
			case <-t.Context().Done():
				return context.Canceled
			}
		}
		return publish(ctx, subject, item, id)
	}
	rig.relays.setOwned(true)
	session := startSessionStandIn(t, rig.url, holder, nil)
	rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
	item, header, id := owedFrame(role, receiptDaemon, holder, key, true)
	seq := storeOwed(t, rig, holder, item, header)
	original := session.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{original}, item)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, holder)
	expireReceiptWait(t, fake)
	backoff := fake.Now().Add(relayPauseFirst)
	fake.AwaitArmedAt(t, "the paused relay's first probe", backoff)
	fake.Set(backoff)
	probe := session.receive(t, 1)[0]
	if probe.seq != seq || probe.msg.Reply != original.msg.Reply {
		t.Fatalf("want the retained probe of sequence %d on %s, got %d on %s", seq, original.msg.Reply, probe.seq, probe.msg.Reply)
	}

	before := rig.sessionConsumer(t, holder)
	delivery := rig.deps.consumers
	budget := relayRestartCallBudget()
	start := fake.Now()
	deadline := start.Add(budget)
	spend := sync.OnceFunc(func() { fake.Advance(budget / 2) })
	delivery.consumers.SetInfoFault(func(name string) error {
		if name == before.Name {
			spend()
		}
		return nil
	})
	t.Cleanup(func() { delivery.consumers.SetInfoFault(nil) })
	session.reply(probe, bus.RelayReplyDone)
	ctx := testwait.Receive(t, "the validated probe to start its receipt publish", publishing)
	if elapsed := fake.Now().Sub(start); elapsed != budget/2 || lockUsers(&delivery.locks, holder) != 1 {
		t.Fatalf("receipt started after %s, want half of %s spent reading the consumer under the session lock", elapsed, budget)
	}
	fake.Set(deadline.Add(-time.Nanosecond))
	if err := ctx.Err(); err != nil {
		t.Fatalf("receipt publish ended before the probe's %s budget: %v", budget, err)
	}
	// The fake clock hides its deadlines from NATS. Wait for cancellation to reach the child
	// context only if the probe still had a timer capable of ending it at this instant.
	armed := fake.Armed()
	fake.Set(deadline)
	if !slices.ContainsFunc(armed, deadline.Equal) && ctx.Err() == nil {
		t.Fatalf("receipt publish still live at the probe's %s deadline after the read spent %s; timers before expiry: %v", budget, budget/2, armed)
	}
	testwait.Receive(t, "the original probe budget to end the receipt publish", ctx.Done())
	if err := ctx.Err(); err != context.DeadlineExceeded {
		t.Fatalf("receipt publish ended with %v, want deadline exceeded", err)
	}
	retryAt := deadline.Add(relayNakDelay)
	fake.AwaitArmedAt(t, "the timed-out receipt's retry delay", retryAt)
	if users := lockUsers(&delivery.locks, holder); users != 0 {
		t.Fatalf("%d callers still hold or wait for the registration lock during receipt retry", users)
	}
	after := rig.sessionConsumer(t, holder)
	requireSameConsumer(t, "the timed-out probe receipt", before, after)
	if after.NumAckPending != 1 || after.AckFloor.Stream >= seq {
		t.Fatalf("the timed-out receipt lost sequence %d: %d pending, floor %d", seq, after.NumAckPending, after.AckFloor.Stream)
	}
	fake.Set(retryAt)
	retry := session.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{retry}, item)
	session.reply(retry, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, holder, seq)
	requireReceipt(t, rig, item, id, key, holder, role)
}

// TestAWholeFrameDoneSendsItsReceiptWhateverNoticeWentOutUnderTheFrame: a frame that owes its sender
// a receipt can go out whole and as the relay's notice in its place under the one token a probe
// sends it again under (sendFrame), since a frame's size can change between sends: a probe carries
// the gap mark an edge owes its session, and the max payload can change. The notice goes under a
// reply subject of its own (noticeReply), so a done says which form it settles: a done for the
// whole frame sends the receipt whether the notice went out after it or before it, and a done for
// the notice sends none, since the session never received the message. Each row has the relay send
// the whole frame, then sends a notice of it and, in one row, the whole frame again through
// sendFrame, as a probe sends them; a gap mark takes the frame past the max payload and makes the
// notice.
func TestAWholeFrameDoneSendsItsReceiptWhateverNoticeWentOutUnderTheFrame(t *testing.T) {
	t.Parallel()
	const (
		afterNotice = "a done for the whole frame after a later notice sends the receipt"
		sentAgain   = "a done for the whole frame sent again after its notice sends the receipt"
		forNotice   = "control: a done for the notice sends none"
	)
	for i, name := range []string{afterNotice, sentAgain, forNotice} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			row := string(rune('a' + i))
			holder, role := "ses_notice_receipt_"+row, "nr"+row
			const key = "k"
			rig, fake := newRelayRigUnownedOnFakeClock(t)
			var publishes atomic.Int32
			rig.relays.cfg.publishDeadLetter = countingPublish(&publishes, 0)(rig.relays.cfg.publishDeadLetter)
			rig.relays.setOwned(true)
			session := startSessionStandIn(t, rig.url, holder, nil)
			rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
			ctx := testwait.Context(t)
			subject := contracts.LegacyAgentSubject(holder)
			streamID, err := rig.relays.cfg.client.StreamID(ctx)
			if err != nil {
				t.Fatalf("read the stream's identity: %v", err)
			}
			info, err := rig.harness.client.JS().StreamInfo(bus.Stream, natsgo.Context(ctx))
			if err != nil {
				t.Fatalf("read the stream: %v", err)
			}
			// The widest plain header the frame can take: a stored time of nine fraction digits and
			// a sequence a thousand past the stream's last. The gap mark adds the same bytes to it
			// whatever the other values are.
			widest := time.Date(2026, time.January, 1, 0, 0, 0, 123456789, time.UTC)
			plain := bus.MessageBytes(&natsgo.Msg{Header: bus.RelayFrameHeader(subject, info.State.LastSeq+1000, streamID, 1, widest, false, bus.RelayGapRetention)})
			marked := bus.MessageBytes(&natsgo.Msg{Header: bus.RelayFrameHeader(subject, info.State.LastSeq+1000, streamID, 1, widest, true, bus.RelayGapRepositoryWithheld)})
			maxPayload := int(rig.harness.client.Conn.MaxPayload())
			// Short receipt headers and no message id, so the stored message, the frame's data
			// under them, fits the max payload where the frame's own data under the relay's
			// headers just does.
			id := "envoy.receipt." + role + ".m"
			header := natsgo.Header{}
			header.Set(receiptsWire, "true")
			header.Set(receiptIDWire, id)
			header.Set(receiptKeyWire, key)
			header.Set(receiptRoleWire, role)
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "publish."+key)
			item.SourceSession = receiptDaemon
			item.Payload = `{"pad":""}`
			size := maxPayload - plain - 8
			item.Payload = `{"pad":"` + strings.Repeat("p", size-len(marshalListenerEnvelope(t, item))) + `"}`
			if got := len(marshalListenerEnvelope(t, item)); got != size {
				t.Fatalf("UNKNOWN: the envelope takes %d bytes, want %d", got, size)
			}
			seq := storeOwed(t, rig, holder, item, header)
			whole := session.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{whole}, item)
			if frame := bus.MessageBytes(whole.msg); frame > maxPayload || frame+marked-plain <= maxPayload {
				t.Fatalf("UNKNOWN: the whole frame takes %d bytes and a gap mark %d more, against a max payload of %d: the whole frame must fit and the marked one must not",
					frame, marked-plain, maxPayload)
			}
			var run *relayRun
			var frameStream string
			withHeldRelayFrame(t, rig, whole, func(frame *relayFrame) { run, frameStream = frame.run, frame.streamID })
			stored, err := rig.harness.client.JS().GetMsg(bus.Stream, seq, natsgo.Context(ctx))
			if err != nil {
				t.Fatalf("read the stored message at %d: %v", seq, err)
			}
			msg := bus.SessionMessage{Subject: stored.Subject, Header: stored.Header, Data: stored.Data, StreamSeq: stored.Sequence, StoredAt: stored.Time, Delivered: 1}
			send := func(gap bool, reason bus.RelayGapReason) relayedFrame {
				t.Helper()
				frame := &relayFrame{streamID: frameStream, gap: gap, gapReason: reason, reply: whole.msg.Reply}
				if err := rig.relays.sendFrame(ctx, run, msg, frame); err != nil {
					t.Fatalf("send the frame again, gap mark %t: %v", gap, err)
				}
				return session.receive(t, 1)[0]
			}
			notice := send(true, bus.RelayGapRepositoryWithheld)
			var payload relayTooLargePayload
			if err := json.Unmarshal([]byte(notice.item.Payload), &payload); err != nil || notice.item.Source != "envoy" || payload.Reason != relayTooLargeReason || payload.StreamSeq != seq {
				t.Fatalf("the marked frame went out as %.300s from %s, want envoy's notice of the message at %d", notice.item.Payload, notice.item.Source, seq)
			}
			answered := whole
			switch name {
			case sentAgain:
				answered = send(false, bus.RelayGapRetention)
				requireFrames(t, []relayedFrame{answered}, item)
			case forNotice:
				answered = notice
			}
			// The session takes the message a second into the rig's fake clock, which starts at the
			// Unix epoch: a receipt is issued when the session took the message (keptRoleReceipt),
			// and an issued_at of 0 is no envelope's (contracts.Envelope.Validate). The receipt
			// wait the frame armed at its send is relayReceiptWait away, so nothing else moves.
			fake.Advance(time.Second)
			session.reply(answered, bus.RelayReplyDone)
			awaitAcked(t, rig.consumers, holder, seq)
			if name != forNotice {
				requireReceipt(t, rig, item, id, key, holder, role)
			} else {
				if n := publishes.Load(); n != 0 {
					t.Fatalf("the relay published %d receipts for a done to the notice, want none", n)
				}
				if sent := reportsOn(t, rig.harness.client, receiptReports); len(sent) != 0 {
					t.Fatalf("the daemon received %+v for a done to the notice, want no receipt", sent)
				}
			}
			// The notice's reply subject is its own, which is what lets a done say which form it
			// answers; it is read last, so a row whose receipt is wrong fails on the receipt.
			if notice.msg.Reply == whole.msg.Reply {
				t.Fatalf("the notice went out under the whole frame's reply subject %s, so no done can say which form it answers", whole.msg.Reply)
			}
		})
	}
}
