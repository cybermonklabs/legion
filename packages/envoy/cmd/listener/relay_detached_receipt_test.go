package main

import (
	"context"
	"encoding/json"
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

const (
	detachedHolder = "ses_detached_receipt"
	detachedTaker  = "ses_detached_receipt_taker"
	detachedKey    = "legion-outbox:54"
	detachedCI     = "notifications.github.acme.widgets.ci.>"
)

type detachedRig struct {
	*delivererRig
	private *privateProjects
	item    contracts.Envelope
	receipt string
	seq     uint64
	rawSeq  uint64
}

func (r *detachedRig) storeRoleMessage(t *testing.T, role string) {
	t.Helper()
	item, header, receipt := owedFrame(role, receiptDaemon, detachedHolder, detachedKey, true)
	r.item, r.receipt, r.seq = item, receipt, storeOwed(t, r.relayRig, detachedHolder, item, header)
}

func (r *detachedRig) storeCICopy(t *testing.T, role string) {
	t.Helper()
	const body = `{"action":"completed","repository":{"full_name":"acme/widgets"},"workflow_job":{"id":53,"head_sha":"abcdef1234567890abcdef1234567890abcdef12","run_attempt":1}}`
	js := r.harness.client.JS()
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "ENVOY_CI_COPIES", Subjects: []string{"envoy.ci.copies.>"}, MaxAge: 12 * time.Hour}); err != nil {
		t.Fatal(err)
	}
	input := contracts.GithubEnvelopeInput{Event: "workflow_job", Delivery: "d-detached", EventID: "raw", TraceID: "trace"}
	if err := json.Unmarshal([]byte(body), &input.Body); err != nil {
		t.Fatal(err)
	}
	raw, ok := contracts.GithubCICopy(input, []byte(body))
	if !ok {
		t.Fatal("fixture has no raw copy")
	}
	raw.SourceSession = receiptDaemon
	r.item = raw
	stored := raw
	stored.Topic = contracts.GitHubCICopyReferenceStreamSubject(raw.Topic)
	store := func(item contracts.Envelope, header natsgo.Header) uint64 {
		t.Helper()
		ack, err := js.PublishMsg(&natsgo.Msg{Subject: item.Topic, Data: marshalListenerEnvelope(t, item), Header: header})
		if err != nil {
			t.Fatal(err)
		}
		return ack.Sequence
	}
	r.rawSeq = store(stored, nil)
	input.EventID = "receipt"
	receipt, err := contracts.GitHubCIReceiptForCopy(input, r.rawSeq, testCopyEpoch(t, js))
	if err != nil {
		t.Fatal(err)
	}
	_, header, id := owedFrame(role, receiptDaemon, detachedHolder, detachedKey, true)
	r.receipt, r.seq = id, store(contracts.GitHubCICopyReference(raw, receipt), header)
}

func (r *detachedRig) remove(t *testing.T) {
	t.Helper()
	streamID, err := r.relays.cfg.client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	r.relays.presenceSweep(streamID, r.seq+1, r.relays.presenceReadStarts())
}

func (r *detachedRig) withholdFromHolder(t *testing.T) {
	t.Helper()
	entry, err := r.deps.sessions.Get(detachedHolder)
	if err != nil {
		t.Fatal(err)
	}
	entry.Projects, entry.BrokerToken = []string{"INFRA"}, true
	if err := r.deps.sessions.Put(detachedHolder, entry); err != nil {
		t.Fatal(err)
	}
	r.private.recordRead([]string{"PRIV"}, "")
}

// A copy that comes after a removal dropped its message, while the message's role receipt is being
// sent, reaches that receipt through each of the relay's own acknowledgements, so the message is
// acknowledged once.
func TestACopyOfAMessageRemovedWhileItsReceiptIsSentIsAcknowledgedOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, role    string
		store         func(*detachedRig, *testing.T, string)
		removedBefore bool
		between       func(*detachedRig, *testing.T)
		holdClaimRead bool
		holdKeptCopy  bool
		held          func(*detachedRig, *testing.T)
		answered      bool
	}{
		{name: "a copy judged before the removal and framed after it", role: "detached-queued", store: (*detachedRig).storeRoleMessage,
			holdClaimRead: true, held: (*detachedRig).remove, answered: true},
		{name: "a copy judged after the removal", role: "detached-framed", store: (*detachedRig).storeRoleMessage, removedBefore: true, answered: true},
		{name: "a takeover whose copy to the kept lane the removal overtakes", role: "detached-taking", store: (*detachedRig).storeRoleMessage,
			between: func(r *detachedRig, t *testing.T) { r.claim(t, detachedTaker, "detached-taking", "") }, holdKeptCopy: true, held: (*detachedRig).remove},
		{name: "a takeover after the removal", role: "detached-taken", store: (*detachedRig).storeRoleMessage, removedBefore: true,
			between: func(r *detachedRig, t *testing.T) { r.claim(t, detachedTaker, "detached-taken", "") }},
		{name: "a copy the listener withholds after the removal", role: "PRIV.detached", store: (*detachedRig).storeRoleMessage, removedBefore: true,
			holdClaimRead: true, held: (*detachedRig).withholdFromHolder},
		{name: "an absent CI copy after the removal", role: "detached-ci", store: (*detachedRig).storeCICopy, removedBefore: true,
			between: func(r *detachedRig, t *testing.T) {
				if err := r.harness.client.JS().DeleteMsg("ENVOY_CI_COPIES", r.rawSeq, natsgo.Context(testwait.Context(t))); err != nil {
					t.Fatalf("delete the raw copy: %v", err)
				}
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := &detachedRig{delivererRig: newDelivererRig(t), private: listedCopy()}
			rig.relays.private = rig.private
			gate := func() (reached chan struct{}, wait, release func()) {
				reached, resume := make(chan struct{}), make(chan struct{})
				release = sync.OnceFunc(func() { close(resume) })
				t.Cleanup(release)
				return reached, sync.OnceFunc(func() { close(reached); <-resume }), release
			}
			judging, holdJudging, releaseJudging := gate()
			sending, holdSending, releaseSending := gate()
			var second atomic.Bool
			setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{
				relayClaimRead: func(string) error {
					if row.holdClaimRead && second.Load() {
						holdJudging()
					}
					return nil
				},
				relayCopy: func(string, uint64) error {
					if row.holdKeptCopy {
						holdJudging()
					}
					return nil
				},
			})
			publish := rig.relays.cfg.publishDeadLetter
			rig.relays.cfg.publishDeadLetter = func(ctx context.Context, subject string, item contracts.Envelope, msgID string) error {
				holdSending()
				return publish(ctx, subject, item, msgID)
			}
			watcher := testnats.Connect(t, rig.url)
			acks, err := watcher.SubscribeSync("$JS.ACK." + bus.Stream + ".>")
			if err != nil {
				t.Fatal(err)
			}
			if err := watcher.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}

			standIn := startSessionStandIn(t, rig.url, detachedHolder, nil)
			rig.subscribe(t, consumerRegistration(detachedHolder, "epoch-1", contracts.LegacyAgentSubject(detachedHolder), detachedCI))
			rig.subscribe(t, consumerRegistration(detachedTaker, "epoch-1"))
			awaitSessionConsumerStored(t, rig.harness.client.Conn, detachedHolder)
			row.store(rig, t, row.role)
			standIn.reply(standIn.next(t, rig.item), bus.RelayReplyDone)
			testwait.Receive(t, "the role receipt's publish", sending)

			if row.removedBefore {
				rig.remove(t)
			}
			if row.between != nil {
				row.between(rig, t)
			}
			second.Store(true)
			rig.subscribe(t, consumerRegistration(detachedHolder, "epoch-2", contracts.LegacyAgentSubject(detachedHolder), detachedCI))
			if row.held != nil {
				testwait.Receive(t, "the relay to judge the second copy", judging)
				row.held(rig, t)
				releaseJudging()
			}
			if row.answered {
				standIn.reply(standIn.next(t, rig.item), bus.RelayReplyDone)
			}
			relayPassedTo(t, rig.relayRig, standIn, detachedHolder)
			releaseSending()
			testwait.Until(t, "the role receipt's result", func() (int, bool) {
				pending := rig.relays.lines.pending()
				return pending, pending == 0
			})
			requireReceipt(t, rig.relayRig, rig.item, rig.receipt, detachedKey, detachedHolder, row.role)
			marker, last := storeAs(t, rig.relayRig, detachedHolder, "marker-")
			standIn.reply(standIn.next(t, marker), bus.RelayReplyDone)
			if taken := acknowledgementsOf(t, acks, rig.seq, last); len(taken) != 1 {
				t.Errorf("the relay acknowledged the message %d times on the wire, %q, want the second copy's alone", len(taken), taken)
			}
		})
	}
}

// A copy framed after a read of another stream retired its message is one more copy of that
// message, whether the message was finished or only received, and whether the relay had judged the
// copy or had it waiting behind another in its pull: the receipt, the completion and the role
// receipt count once each. The read takes the message out of the owed gauges and leaves its open
// receipt open. The second run's start makes the consumer again, so each receipt after it is one of
// a message handed over.
func TestACopyFramedAfterItsMessagesStreamWasReplacedCountsAsOneOfItsCopies(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, role string
		behind     bool
		finished   bool
	}{
		{name: "a finished role message, judged", role: "replaced-judged", finished: true},
		{name: "a finished role message, behind another", role: "replaced-behind", behind: true, finished: true},
		{name: "a finished plain message, behind another", behind: true, finished: true},
		{name: "a received role message, judged", role: "replaced-received"},
		{name: "a received role message, behind another", role: "replaced-received-behind", behind: true},
		{name: "a received plain message, behind another", behind: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := &detachedRig{delivererRig: newDelivererRig(t)}
			met := countOutcomes(rig.relayRig)
			var second atomic.Bool
			judging, judged := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(judged) })
			t.Cleanup(release)
			hold := sync.OnceFunc(func() { close(judging); <-judged })
			setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayClaimRead: func(string) error {
				if second.Load() {
					hold()
				}
				return nil
			}})
			var sends atomic.Int32
			publish := rig.relays.cfg.publishDeadLetter
			rig.relays.cfg.publishDeadLetter = func(ctx context.Context, subject string, item contracts.Envelope, msgID string) error {
				sends.Add(1)
				return publish(ctx, subject, item, msgID)
			}
			settled := func() {
				testwait.Until(t, "the relay's receipts to end", func() (int, bool) {
					pending := rig.relays.lines.pending()
					return pending, pending == 0
				})
			}
			standIn := startSessionStandIn(t, rig.url, detachedHolder, nil)
			rig.subscribe(t, consumerRegistration(detachedHolder, "epoch-1"))
			awaitSessionConsumerStored(t, rig.harness.client.Conn, detachedHolder)
			var ahead contracts.Envelope
			var others float64
			if row.behind {
				item, header, _ := owedFrame("replaced-ahead", receiptDaemon, detachedHolder, "legion-outbox:55", false)
				storeOwed(t, rig.relayRig, detachedHolder, item, header)
				ahead, others = item, 1
				standIn.next(t, ahead)
			}
			receipts := int32(1)
			if row.role != "" {
				rig.storeRoleMessage(t, row.role)
			} else {
				rig.item, rig.seq = storeAs(t, rig.relayRig, detachedHolder, "replaced-")
				receipts = 0
			}
			first := standIn.next(t, rig.item)
			second.Store(true)
			rig.subscribe(t, consumerRegistration(detachedHolder, "epoch-2"))
			testwait.Receive(t, "the relay to judge a copy of its second run", judging)
			answer, done, open, sent := bus.RelayReplyReceived, 0.0, 1.0, int32(0)
			if row.finished {
				answer, done, open, sent = bus.RelayReplyDone, 1, 0, receipts
			}
			standIn.reply(first, answer)
			awaitCounts(t, met, outcomeCounts{handoverReceiptsMetric: 1, doneOutcome: done, openReceiptsMetric: open})
			rig.relays.presenceSweep("stream-replacing", 1, rig.relays.presenceReadStarts())
			settled()
			requireCounts(t, met, outcomeCounts{owedSeries(recipientLive): 0, owedSeries(recipientUnresponsive): 0, awaitingReceiptMetric: 0, openReceiptsMetric: open})
			if got := sends.Load(); got != sent {
				t.Fatalf("the read of another stream sent %d role receipts, want %d", got, sent)
			}
			release()
			if row.behind {
				standIn.reply(standIn.next(t, ahead), bus.RelayReplyDone)
			}
			standIn.reply(standIn.next(t, rig.item), bus.RelayReplyDone)
			relayPassedTo(t, rig.relayRig, standIn, detachedHolder)
			settled()
			requireCounts(t, met, outcomeCounts{sentOutcome: 3 + 2*others, redeliveredOutcome: 1 + others, handoverReceiptsMetric: 1 + others, receivedOutcome: 1, doneOutcome: 2 + others, openReceiptsMetric: 0})
			if row.role != "" {
				requireReceipt(t, rig.relayRig, rig.item, rig.receipt, detachedKey, detachedHolder, row.role)
			}
			if got := sends.Load(); got != receipts {
				t.Errorf("the relay sent %d role receipts for the message, want %d", got, receipts)
			}
		})
	}
}

func acknowledgementsOf(t *testing.T, acks *natsgo.Subscription, seq, last uint64) []string {
	t.Helper()
	var taken []string
	for {
		ack, err := acks.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("read the acknowledgements on the wire: %v", err)
		}
		if string(ack.Data) != "+ACK" {
			continue
		}
		named := *ack
		named.Reply = ack.Subject
		meta, err := named.Metadata()
		if err != nil {
			t.Fatalf("read the delivery %q names: %v", ack.Subject, err)
		}
		switch meta.Sequence.Stream {
		case last:
			return taken
		case seq:
			taken = append(taken, ack.Subject)
		}
	}
}
