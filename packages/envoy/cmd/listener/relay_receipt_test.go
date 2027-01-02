package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newReceiptRelayRig(t *testing.T, seam func(next func(context.Context, string, contracts.Envelope, string) error) func(context.Context, string, contracts.Envelope, string) error) *relayRig {
	t.Helper()
	return newReceiptRelayRigAs(t, nil, seam)
}

func newReceiptRelayRigAs(t *testing.T, edge *edgeGrant, seam func(next func(context.Context, string, contracts.Envelope, string) error) func(context.Context, string, contracts.Envelope, string) error) *relayRig {
	t.Helper()
	rig := newRelayRigUnownedAsWith(t, relayPauseFirst, relayPauseMax, edge, bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	if seam != nil {
		rig.relays.cfg.publishDeadLetter = seam(rig.relays.cfg.publishDeadLetter)
	}
	rig.relays.setOwned(endlessTerm())
	return rig
}

func storeOwed(t *testing.T, rig *relayRig, sessionID string, item contracts.Envelope, header natsgo.Header) uint64 {
	t.Helper()
	return storeOwedBody(t, rig, sessionID, item, marshalListenerEnvelope(t, item), header)
}

func storeOwedBody(t *testing.T, rig *relayRig, sessionID string, item contracts.Envelope, data []byte, header natsgo.Header) uint64 {
	t.Helper()
	if role, ok := strings.CutPrefix(item.Topic, contracts.RoleTopicPrefix); ok {
		if _, _, err := rig.harness.registry.SetRole(sessionID, rig.harness.config.machineID, role, false); err != nil {
			t.Fatalf("claim %s for %s: %v", role, sessionID, err)
		}
	}
	ack, err := rig.harness.client.JS().PublishMsg(&natsgo.Msg{Subject: contracts.LegacyAgentSubject(sessionID), Data: data, Header: header})
	if err != nil {
		t.Fatalf("store the frame of %s on %s's agent subject: %v", item.EventID, sessionID, err)
	}
	return ack.Sequence
}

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
	met := countOutcomes(rig)
	rig.relays.cfg.outcomes = rig.deps.consumers.outcomes
	rig.relays.setOwned(endlessTerm())
	session := startSessionStandIn(t, rig.url, holder, nil)
	rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
	item, header, id := owedFrame(role, receiptDaemon, holder, key, true)
	seq := storeOwed(t, rig, holder, item, header)
	requireFrames(t, session.receive(t, 1), item)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, holder)
	backoff := expireReceiptWaitIntoPause(t, fake, relayPauseFirst)
	fake.Set(backoff)
	probe := session.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{probe}, item)
	if reports := reportsOn(t, rig.harness.client, receiptReports); len(reports) != 0 {
		t.Fatalf("the daemon holds %+v before the session answered the probe, want nothing", reports)
	}
	session.reply(probe, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, holder, seq)
	requireReceipt(t, rig, item, id, key, holder, role)
	requireCounts(t, met, outcomeCounts{outcomeSeries(outcomeDone): 1, outcomeSeries(outcomeDeadLetter): 0})
}

func TestARetainedProbeWaitsForTheReceiptRetryDelayBeforeRewind(t *testing.T) {
	t.Parallel()
	checkRetainedProbeReceiptRetry(t, 0)
}

func TestARetainedProbeWaitsForTheFullReceiptRetryDelayAfterNAK(t *testing.T) {
	t.Parallel()
	checkRetainedProbeReceiptRetry(t, 300*time.Millisecond)
}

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
	rig.relays.setOwned(endlessTerm())
	session := startSessionStandIn(t, rig.url, holder, nil)
	rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
	item, header, id := owedFrame(role, receiptDaemon, holder, key, true)
	seq := storeOwed(t, rig, holder, item, header)
	original := session.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{original}, item)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, holder)
	backoff := expireReceiptWaitIntoPause(t, fake, relayPauseFirst)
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
	t.Run("a frame that names its sender under a second spelling sends the receipt to its exact key", func(t *testing.T) {
		t.Parallel()
		rig := newReceiptRelayRig(t, nil)
		const holder, role, key = "ses_relay_receipt_spelled", "relay-receipt-spelled", "legion-outbox:28"
		standIn := startSessionStandIn(t, rig.url, holder, answerDone)
		rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
		item, header, id := owedFrame(role, receiptDaemon, holder, key, true)
		seq := storeOwedBody(t, rig, holder, item, sourceRuleSenderBody(t, item, receiptDaemon, `,"Source_Session":"slack"`), header)
		standIn.receive(t, 1)
		awaitAcked(t, rig.consumers, holder, seq)
		requireReceipt(t, rig, item, id, key, holder, role)
	})
	t.Run("a session that answers done late sends the receipt at its done", func(t *testing.T) {
		t.Parallel()
		rig := newReceiptRelayRig(t, nil)
		const holder, role, key = "ses_relay_receipt_late", "relay-receipt-late", "legion-outbox:22"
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
	t.Run("a failing receipt cannot retry after handover", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name string
			left time.Duration
			lost bool
			want int
		}{
			{name: "still within the bound", left: time.Minute, want: 1},
			{name: "bound expires while publishing"},
			{name: "session moves while publishing", left: time.Minute, lost: true},
		} {
			t.Run(row.name, func(t *testing.T) {
				run := &relayRun{sessionID: "ses_receipt_handover"}
				var left atomic.Int64
				left.Store(int64(time.Minute))
				var relays *sessionRelays
				rig := newReceiptRelayRig(t, func(_ func(context.Context, string, contracts.Envelope, string) error) func(context.Context, string, contracts.Envelope, string) error {
					return func(context.Context, string, contracts.Envelope, string) error {
						left.Store(int64(row.left))
						if row.lost {
							relays.disown(run)
						}
						return natsgo.ErrTimeout
					}
				})
				relays = rig.relays
				relays.setOwned(&relayTerm{ctx: t.Context(), handedOver: func() time.Duration { return time.Duration(left.Load()) }})
				item, header, _ := owedFrame("receipt-handover", receiptDaemon, run.sessionID, "legion-outbox:31", true)
				naks := &nakLadderAcker{}
				acker := &answerCountingAcker{SessionAcker: naks}
				owed := &relayRoleReceipt{owed: bus.KeepOf(contracts.LegacyAgentSubject(run.sessionID), header).Receipt, item: roleReceiptItem(item), delivered: 1}
				relays.settleOwedReceipt(t.Context(), run.sessionID, nil, nil, owed, &relayFrame{run: run, acker: acker, delivered: 1})
				if got := len(naks.delays); got != row.want || int(acker.answers.Load()) != row.want {
					t.Fatalf("sent %d naks, %d total answers; want %d naks and no other answers", got, acker.answers.Load(), row.want)
				}
			})
		}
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

// Only an edge's relay socket can withhold a frame from its session, and it answers on the edge's
// reply family, so a session that marks its own done withheld on an ordinary inbox has completed
// the message and its sender gets the receipt.
func TestADoneAnswerForAWithheldFrameSendsNoReceipt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, holder string
		marked, edge bool
	}{
		{"case: a done for a frame the socket withheld", "ses_relay_receipt_withheld_case", true, true},
		{"control: a done for a frame the session took", "ses_relay_receipt_withheld_control", false, false},
		{"control: a done the session itself marked withheld", "ses_relay_receipt_withheld_own", true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			var edge *edgeGrant
			if row.edge {
				edge = testEdgeGrant(t, metrics.New())
			}
			rig := newReceiptRelayRigAs(t, edge, countingPublish(&calls, 0))
			holder := row.holder
			standIn := startSessionStandIn(t, rig.url, holder, nil)
			rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
			item, header, id := owedFrame("relay-receipt-withheld", receiptDaemon, holder, "legion-outbox:26", true)
			seq := storeOwed(t, rig, holder, item, header)
			frame := standIn.receive(t, 1)[0]
			done := natsgo.NewMsg(frame.msg.Reply)
			done.Data = []byte(bus.RelayReplyDone)
			if row.marked {
				done.Header.Set(relayHeaderAnswer, relayAnswerWithheld)
				done.Header.Set(relayHeaderAnswerReason, withheldProjectNotHeld)
				done.Header.Set(relayHeaderWithheld, "true")
			}
			if err := standIn.conn.PublishMsg(done); err != nil {
				t.Fatalf("answer the frame done: %v", err)
			}
			awaitAcked(t, rig.consumers, holder, seq)
			if row.edge {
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
// sends its sender no receipt, since the session never received it.
func TestAWithheldRoleMessageCountsItsRefusalAndSendsNoReceipt(t *testing.T) {
	t.Parallel()
	const holder, role, key = "ses_withheld_receipt", "withheld-receipt", "legion-outbox:32"
	rig := newEdgeOutcomeRig(t)
	rig.relays.setOwned(endlessTerm())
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
	if err := watcher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}

	socketOver(t, rig.relayRig, holder, []string{"PRIV"}).withhold(frame.msg, frame.msg.Header.Get(bus.RelayHeaderSubject), frameDrops(withheldProjectNotHeld), nil)
	answer := testwait.Receive(t, "the socket's answer to the withheld frame", answers)
	awaitAcked(t, rig.consumers, holder, seq)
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
	rig.relays.setOwned(endlessTerm())
	session := startSessionStandIn(t, rig.url, holder, nil)
	rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
	item, header, id := owedFrame(role, receiptDaemon, holder, key, true)
	seq := storeOwed(t, rig, holder, item, header)
	original := session.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{original}, item)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, holder)
	backoff := expireReceiptWaitIntoPause(t, fake, relayPauseFirst)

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

// A near-limit role message goes out whole and is left unanswered, so the relay pauses on it; its
// pause probe sends it again naming its sending, which leaves the frame no room, so the probe's
// copy goes out as its notice, under a reply subject of its own. The session answers one of the two
// copies done, and the probe's settlement acknowledges the message: a done to the whole copy
// completes it and sends the role receipt to its sender. The counts are read once the relay has
// read the done, which retires the frame, so a wrong count fails before the settlement is awaited.
// Control: a done to the notice counts the message's too_large refusal and no completion, and sends
// no receipt.
func TestAWholeFrameDoneSendsItsReceiptWhateverNoticeWentOutUnderTheFrame(t *testing.T) {
	t.Parallel()
	const (
		toWhole   = "a done to the whole copy after its probe's notice sends the receipt"
		forNotice = "control: a done for the notice sends none"
	)
	for i, name := range []string{toWhole, forNotice} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			row := string(rune('a' + i))
			holder, role := "ses_notice_receipt_"+row, "nr"+row
			const key = "k"
			rig, fake := newRelayRigUnownedOnFakeClock(t)
			met := countOutcomes(rig)
			var publishes atomic.Int32
			rig.relays.cfg.publishDeadLetter = countingPublish(&publishes, 0)(rig.relays.cfg.publishDeadLetter)
			rig.relays.setOwned(endlessTerm())
			session := startSessionStandIn(t, rig.url, holder, nil)
			rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
			message := newNearLimitRoleMessage(t, rig, holder, role, key)
			seq := storeOwed(t, rig, holder, message.item, message.header)
			whole := session.receive(t, 1)[0]
			message.requireWholeFitsAndItsProbeDoesNot(t, whole)
			awaitSessionConsumerStored(t, rig.harness.client.Conn, holder)
			expireReceiptWait(t, fake)
			backoff := fake.Now().Add(relayPauseFirst)
			fake.AwaitArmedAt(t, "the paused relay's first probe", backoff)
			fake.Set(backoff)
			notice := session.receive(t, 1)[0]
			requireNoticeOf(t, notice, seq)
			answered := whole
			if name == forNotice {
				answered = notice
			}
			session.reply(answered, bus.RelayReplyDone)
			frameToken := whole.msg.Reply[strings.LastIndexByte(whole.msg.Reply, '.')+1:]
			testwait.Until(t, "the relay to read the done and retire the probe's frame", func() (bool, bool) {
				rig.relays.framesMu.Lock()
				defer rig.relays.framesMu.Unlock()
				_, live := rig.relays.frames[frameToken]
				return !live, !live
			})
			if name != forNotice {
				requireCounts(t, met, outcomeCounts{doneOutcome: 1, refusedOutcome: 0})
			} else {
				requireCounts(t, met, outcomeCounts{doneOutcome: 0, refusedOutcome: 1, tooLargeRefusal: 1})
			}
			awaitAcked(t, rig.consumers, holder, seq)
			if name != forNotice {
				requireReceipt(t, rig, message.item, message.id, key, holder, role)
			} else {
				if n := publishes.Load(); n != 0 {
					t.Fatalf("the relay published %d receipts for a done to the notice, want none", n)
				}
				if sent := reportsOn(t, rig.harness.client, receiptReports); len(sent) != 0 {
					t.Fatalf("the daemon received %+v for a done to the notice, want no receipt", sent)
				}
			}
			if notice.msg.Reply == whole.msg.Reply {
				t.Fatalf("the notice went out under the whole frame's reply subject %s, so no done can say which form it answers", whole.msg.Reply)
			}
		})
	}
}

func TestAReceiptRefusedWhereAnotherSendCouldHaveDrawnTheRefusalIsSentAgainOrCountedNotStored(t *testing.T) {
	t.Parallel()
	const holder, role, key = "ses_uncertain_receipt", "uncertain-receipt", "legion-outbox:33"
	uncertain := fmt.Errorf("bus: %w to %q: %w: nats: permissions violation: Permissions Violation for Publish to %q",
		bus.ErrPublishUncertain, receiptReports, bus.ErrPublishUnconfirmed, receiptReports)
	stored := fmt.Errorf("bus: publish to %q: %w: %w", receiptReports, bus.ErrUnacknowledged, uncertain)
	denied := fmt.Errorf("bus: %w to %q: %w", bus.ErrPublishDenied, receiptReports, natsgo.ErrPermissionViolation)
	for _, row := range []struct {
		name       string
		err        error
		delivered  uint64
		line       string
		level      string
		counted    []string
		acks, naks int32
		term       *relayTerm
	}{
		{"a refusal another send could have drawn before the last delivery", stored, 1, roleReceiptAgainLine, "WARN", nil, 0, 1, endlessTerm()},
		{"a refusal another send could have drawn at the last delivery", stored, relayReceiptDeliveries, roleReceiptNotStoredLine, "WARN", []string{"not_stored"}, 1, 0, endlessTerm()},
		{"control: a receipt the grant denies", denied, 1, roleReceiptRefusedLine, "ERROR", []string{"refused"}, 1, 0, endlessTerm()},
		{"a refusal another send could have drawn before the last delivery on a pod with no hand-over time left", stored, 1, roleReceiptLeftLine, "WARN", nil, 0, 0, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logs := &lockedBuffer{}
			m := &sessionRelays{nakDelay: relayNakDelay, logger: logging.NewWithWriter("test", logs), term: row.term}
			m.cfg.roleReceipts = metrics.New().NewCounter("test_role_receipts", "test")
			m.cfg.publishDeadLetter = func(context.Context, string, contracts.Envelope, string) error { return row.err }
			item, _, receiptID := owedFrame(role, receiptDaemon, holder, key, true)
			acker := &countingAcker{}
			owed := &relayRoleReceipt{owed: bus.KeptReceipt{ID: receiptID, Key: key, Role: role}, item: roleReceiptItem(item), storedAt: time.Now(), delivered: row.delivered}
			frame := &relayFrame{run: &relayRun{sessionID: holder}, acker: acker, delivered: row.delivered, receipt: owed}
			m.settleOwedReceipt(t.Context(), holder, nil, nil, owed, frame)
			if acker.acks.Load() != row.acks || acker.naks.Load() != row.naks {
				t.Fatalf("the receipt that failed with %v acked the frame %d times and gave it back %d times, want %d and %d", row.err, acker.acks.Load(), acker.naks.Load(), row.acks, row.naks)
			}
			if lines := linesIn(logs.String(), row.line, map[string]any{"level": row.level, "receipt": receiptID}); len(lines) != 1 {
				t.Fatalf("the receipt that failed with %v logged %d lines %q at %s, want 1:\n%s", row.err, len(lines), row.line, row.level, logs.String())
			}
			var counted []string
			for _, sample := range m.cfg.roleReceipts.Samples() {
				if sample.Value != 0 {
					counted = append(counted, sample.Labels[0][1])
				}
			}
			if !slices.Equal(counted, row.counted) {
				t.Fatalf("the receipt that failed with %v counted results %v, want %v", row.err, counted, row.counted)
			}
		})
	}
}
