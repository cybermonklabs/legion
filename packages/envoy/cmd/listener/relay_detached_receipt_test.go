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
	"github.com/sjawhar/envoy/clock/clocktest"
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

func detachedGate(t *testing.T) (reached chan struct{}, wait, release func()) {
	reached, resume := make(chan struct{}), make(chan struct{})
	release = sync.OnceFunc(func() { close(resume) })
	t.Cleanup(release)
	return reached, sync.OnceFunc(func() { close(reached); <-resume }), release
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
	entry.ProjectsCheckedAt = r.private.now().UnixMilli()
	if err := r.deps.sessions.Put(detachedHolder, entry); err != nil {
		t.Fatal(err)
	}
	r.private.recordRead([]string{"PRIV"}, "", r.private.now())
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
			judging, holdJudging, releaseJudging := detachedGate(t)
			sending, holdSending, releaseSending := detachedGate(t)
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
// receipt open. The second run's start has the unconfirmed messages put back, so each receipt after
// it is one of a message handed over.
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
			judging, hold, release := detachedGate(t)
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
				(&outcomeRig{relayRig: rig.relayRig}).awaitStarted(t, detachedHolder)
				rig.answerFirst(t, standIn, detachedHolder)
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
			awaitCounts(t, met, outcomeCounts{handoverReceiptsMetric: 1, doneOutcome: done + others, openReceiptsMetric: open})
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
			requireCounts(t, met, outcomeCounts{sentOutcome: 3 + 3*others, redeliveredOutcome: 1 + others, handoverReceiptsMetric: 1 + others, receivedOutcome: 1 + others, doneOutcome: 2 + 2*others, openReceiptsMetric: 0})
			if row.role != "" {
				requireReceipt(t, rig.relayRig, rig.item, rig.receipt, detachedKey, detachedHolder, row.role)
			}
			if got := sends.Load(); got != receipts {
				t.Errorf("the relay sent %d role receipts for the message, want %d", got, receipts)
			}
		})
	}
}

// A relay that ends with a message of a replaced stream settles the role receipt that message owes,
// since no later relay is handed the message: a receipt left owed is sent, and one being sent gives
// up a failure that can pass and acknowledges its copy, where a nak would ask for a copy that
// cannot come.
func TestARelaysEndSettlesTheRoleReceiptOfAReplacedStreamsMessage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, role string
		sending    bool
	}{
		{name: "left owed by a completion after the read", role: "replaced-owed"},
		{name: "being sent", role: "replaced-sending", sending: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := &detachedRig{delivererRig: newDelivererRig(t)}
			met := countOutcomes(rig.relayRig)
			var second atomic.Bool
			judging, hold, releaseJudging := detachedGate(t)
			setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayClaimRead: func(string) error {
				if second.Load() {
					hold()
				}
				return nil
			}})
			publishing, published := make(chan struct{}, 8), make(chan struct{})
			releasePublish := sync.OnceFunc(func() { close(published) })
			t.Cleanup(releasePublish)
			publish := rig.relays.cfg.publishDeadLetter
			rig.relays.cfg.publishDeadLetter = func(ctx context.Context, subject string, item contracts.Envelope, msgID string) error {
				publishing <- struct{}{}
				if row.sending {
					<-published
					return errOrderReceiptUnstored
				}
				return publish(ctx, subject, item, msgID)
			}
			watcher := testnats.Connect(t, rig.url)
			answers, err := watcher.SubscribeSync("$JS.ACK." + bus.Stream + ".>")
			if err != nil {
				t.Fatal(err)
			}
			if err := watcher.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			standIn := startSessionStandIn(t, rig.url, detachedHolder, nil)
			rig.subscribe(t, consumerRegistration(detachedHolder, "epoch-1"))
			awaitSessionConsumerStored(t, rig.harness.client.Conn, detachedHolder)
			rig.storeRoleMessage(t, row.role)
			first := standIn.next(t, rig.item)
			if !row.sending {
				second.Store(true)
				rig.subscribe(t, consumerRegistration(detachedHolder, "epoch-2"))
				testwait.Receive(t, "the relay to judge a copy of its second run", judging)
			}
			rig.relays.presenceSweep("stream-replacing", 1, rig.relays.presenceReadStarts())
			standIn.reply(first, bus.RelayReplyDone)
			awaitCounts(t, met, outcomeCounts{doneOutcome: 1})
			if row.sending {
				testwait.Receive(t, "the role receipt's publish", publishing)
			}
			if out := len(publishing); out != 0 {
				t.Fatalf("the relay sent %d role receipts before its end, want none beside the one held", out)
			}
			rig.relays.setOwned(false)
			releaseJudging()
			testwait.Eventually(t, "the relay to end", func() bool {
				rig.relays.framesMu.Lock()
				defer rig.relays.framesMu.Unlock()
				return len(rig.relays.records) == 0
			})
			releasePublish()
			testwait.Until(t, "the relay's receipts to end", func() (int, bool) {
				pending := rig.relays.lines.pending()
				return pending, pending == 0
			})
			if !row.sending {
				requireReceipt(t, rig.relayRig, rig.item, rig.receipt, detachedKey, detachedHolder, row.role)
				if sent := len(publishing); sent != 1 {
					t.Errorf("the relay's end sent %d role receipts, want one", sent)
				}
				return
			}
			for {
				answer, err := answers.NextMsgWithContext(testwait.Context(t))
				if err != nil {
					t.Fatalf("read the relay's answer to the copy whose receipt was being sent: %v", err)
				}
				named := *answer
				named.Reply = answer.Subject
				meta, err := named.Metadata()
				if err != nil {
					t.Fatalf("read the delivery %q names: %v", answer.Subject, err)
				}
				if meta.Sequence.Stream != rig.seq || string(answer.Data) == "+WPI" {
					continue
				}
				if string(answer.Data) != "+ACK" {
					t.Errorf("the relay answered the copy %q after its receipt's failed write, want +ACK", answer.Data)
				}
				return
			}
		})
	}
}

// A relay's restart plans its consumer on the stream it read, and the create takes the stream's
// name. Where the stream is made again in between, the consumer stands on the new stream, whose
// sequences name other messages: the relay counts the new stream's message as its own and sends its
// role receipt, whatever the old stream's message at that sequence came to.
func TestAConsumerCreatedAcrossAStreamReplacementTakesTheNewStreamsMessagesAsItsOwn(t *testing.T) {
	t.Parallel()
	const sessionID, oldRole, newRole = "ses_replaced_in_create", "replaced-before", "replaced-after"
	rig, fake := newRelayRigUnownedOnFakeClock(t)
	fake.Advance(time.Second)
	met := countOutcomes(rig)
	rig.deps.consumers.consumerCounts = newSessionConsumerCounts(met)
	records, logged := newTestRelayLog(t)
	rig.relays.setLog(records)
	rig.relays.setOwned(true)
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	oldItem, oldHeader, oldReceipt := owedFrame(oldRole, receiptDaemon, sessionID, "legion-outbox:61", true)
	oldSeq := storeOwed(t, rig, sessionID, oldItem, oldHeader)
	first := standIn.next(t, oldItem)

	creating, hold, release := detachedGate(t)
	consumers := rig.deps.consumers.consumers
	consumers.SetCreateFault(func(string) error { hold(); return nil })
	t.Cleanup(func() { consumers.SetCreateFault(nil) })
	leavePullWaiting(t, rig.harness.client.Conn, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	testwait.Receive(t, "the second run's restart to plan its consumer", creating)
	standIn.reply(first, bus.RelayReplyDone)
	awaitCounts(t, met, outcomeCounts{doneOutcome: 1})
	recreateStream(t, rig.harness.client, false)
	newItem, newHeader, newReceipt := owedFrame(newRole, receiptDaemon, sessionID, "legion-outbox:62", true)
	newSeq := storeOwed(t, rig, sessionID, newItem, newHeader)
	if newSeq != oldSeq {
		t.Fatalf("the plant did not take: the new stream holds its message at %d, want the old one's sequence %d", newSeq, oldSeq)
	}
	remade, err := rig.harness.client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	rig.relays.presenceSweep(remade, 1, rig.relays.presenceReadStarts())
	release()
	awaitFrameOrRetry(t, standIn, fake)

	standIn.reply(standIn.next(t, newItem), bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, sessionID, newSeq)
	testwait.Until(t, "the relay's receipts to end", func() (int, bool) {
		pending := rig.relays.lines.pending()
		return pending, pending == 0
	})
	var sent []string
	for _, receipt := range reportsOn(t, rig.harness.client, receiptReports) {
		sent = append(sent, receipt.DedupeKey)
	}
	slices.Sort(sent)
	want := []string{oldReceipt, newReceipt}
	slices.Sort(want)
	if !slices.Equal(sent, want) {
		t.Errorf("the relay sent the role receipts %q, want one for each message, %q", sent, want)
	}
	requireCounts(t, met, outcomeCounts{sentOutcome: 2, redeliveredOutcome: 0, doneOutcome: 2, consumerRestartsMetric + `{reason="` + consumerRestartRedeliver + `"}`: 1})
	if records := relayRecordsIn(logged.String(), relayEventConsumerRecreated, map[string]any{"session_id": sessionID}); len(records) != 1 {
		t.Errorf("the recreation wrote %d consumer_recreated records, want one: %v", len(records), records)
	}
}

// A run whose consumer is gone ends and leaves its relay to the session's next registration. It can
// frame no copy, so a read of another stream clears the messages of its stream at once and leaves
// their open receipts open.
func TestAReadOfAnotherStreamClearsTheMessagesOfARunThatEndedAtOnce(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	rig.relays.setOwned(true)
	const sessionID = "ses_replaced_run_ended"
	standIn, open := rig.openReceipt(t, sessionID)
	returnRun(t, relayEndCase{rig: rig, sessionID: sessionID, standIn: standIn, open: open})
	if view, live := rig.relayOf(sessionID); !live || len(view.identities) == 0 || view.open != 1 {
		t.Fatalf("the plant did not take: after its run ended the relay is live %t and holds %+v, want its messages and one open receipt", live, view)
	}
	rig.relays.presenceSweep("stream-replacing", 1, rig.relays.presenceReadStarts())
	if view, live := rig.relayOf(sessionID); !live || !view.empty() || view.open != 1 {
		t.Errorf("after a read of another stream the relay is live %t and holds %+v, want no message and the one open receipt", live, view)
	}
	requireCounts(t, rig.met, outcomeCounts{openReceiptsMetric: 1, openReceiptsTotalMetric: 0, awaitingReceiptMetric: 0})
}

// A run that finds its session moved away ends its relay. Where the session is back before the loop
// looks, the loop keeps that run until a registration, and the run keeps nothing of the relay.
func TestARunTheLoopKeepsAfterItsSessionCameBackKeepsNothingOfItsEndedRelay(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	gate := newLoopGate(t, rig.relays)
	const sessionID = "ses_replaced_came_back"
	var back atomic.Bool
	looked := make(chan *relayRun, 64)
	rig.relays.beforeApplyLock = func(applied string, _ relayEvent) {
		if applied == sessionID && back.Load() {
			looked <- rig.relays.relays[sessionID]
		}
	}
	rig.relays.setOwned(true)
	standIn, open := rig.openReceipt(t, sessionID)
	run := rig.runOf(t, open)
	stays, _ := rig.harness.sessions.Lookup(sessionID)
	_, deadline := rig.pauseOn(t, standIn, sessionID)
	gate.holdLoop(t, rig.relays)
	moveElsewhere(t, rig, sessionID)
	rig.fake.Set(deadline)
	awaitEnded(t, run)
	if err := rig.harness.sessions.Put(sessionID, stays); err != nil {
		t.Fatalf("move %s back: %v", sessionID, err)
	}
	testwait.Eventually(t, "the listener to read that the session is back", func() bool {
		ours, _, _ := rig.relays.wanted(sessionID)
		return ours
	})
	back.Store(true)
	gate.release()
	if kept := testwait.Receive(t, "the loop to look at the session", looked); kept != run {
		t.Fatalf("the loop holds run %p, want the one that ended, %p", kept, run)
	}
	rig.relays.framesMu.Lock()
	record := run.relay
	rig.relays.framesMu.Unlock()
	if record != nil {
		t.Errorf("the run the loop keeps still holds its ended relay %s", record.id)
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

func awaitFrameOrRetry(t *testing.T, standIn *sessionStandIn, fake *clocktest.Fake) {
	t.Helper()
	retry := fake.Now().Add(relayRetryFirst)
	testwait.Eventually(t, "the restart to send a frame or to wait for its retry", func() bool {
		if len(standIn.frames) > 0 {
			return true
		}
		_, retried := fake.SetWhen(func(_ time.Time, armed []time.Time) (time.Time, bool) {
			return retry, slices.ContainsFunc(armed, retry.Equal)
		})
		return retried
	})
}

// A read of a stream the relay has left can name messages of that stream while the relay's consumer
// stands on the next one. The floor of that consumer is the next stream's alone.
func TestAStaleReadOfTheStreamBeforeKeepsTheNextStreamsFloor(t *testing.T) {
	t.Parallel()
	const sessionID, role, bound = "ses_floor_of_the_next", "floor-of-the-next", 8
	rig := newOutcomeRig(t)
	rig.relays.doneRangesBound, rig.relays.floorReadInterval, rig.relays.nakDelay = bound, time.Minute, time.Hour
	var publishes atomic.Int32
	publish := rig.relays.cfg.publishDeadLetter
	rig.relays.cfg.publishDeadLetter = func(ctx context.Context, subject string, item contracts.Envelope, msgID string) error {
		if publishes.Add(1) == 1 {
			return errOrderReceiptUnstored
		}
		return publish(ctx, subject, item, msgID)
	}
	rig.relays.setOwned(true)
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.register(t, sessionID)
	rig.awaitStarted(t, sessionID)
	var last uint64
	for range bound {
		item, seq := storeAs(t, rig.relayRig, sessionID, "open-")
		standIn.reply(standIn.next(t, item), bus.RelayReplyReceived)
		last = seq
	}
	rig.awaitRelay(t, sessionID, "hold every message's open receipt", func(view relayView) bool { return view.open == bound })
	before, err := rig.harness.client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	since := rig.relays.presenceReadStarts()

	generation := rig.awaitStarted(t, sessionID).generation
	recreateStream(t, rig.harness.client, false)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	rig.awaitRelay(t, sessionID, "start on the stream made again", func(view relayView) bool { return !view.generation.Equal(generation) })
	item, header, receipt := owedFrame(role, receiptDaemon, sessionID, "legion-outbox:71", true)
	owed := storeOwed(t, rig.relayRig, sessionID, item, header)
	standIn.reply(standIn.next(t, item), bus.RelayReplyDone)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 1})
	testwait.Until(t, "the role receipt's first write to fail", func() (int32, bool) {
		written := publishes.Load()
		return written, written == 1 && rig.relays.lines.pending() == 0
	})
	if err := rig.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: owed + 1}); err != nil {
		t.Fatal(err)
	}
	awaitAcked(t, rig.consumers, sessionID, owed)
	rig.subscribe(t, strings.Replace(consumerRegistration(sessionID, "epoch-2"), `{`, `{"title":"another title",`, 1))
	rig.awaitRelay(t, sessionID, "hold the floor of its registration", func(view relayView) bool { return view.pending.ackFloor == owed })

	rig.relays.presenceSweep(before, last+1, since)
	view := rig.awaitRelay(t, sessionID, "end any read of its consumer", func(view relayView) bool { return !view.reading })
	if view.pending.ackFloor != owed || view.pending.streamID == before {
		t.Errorf("after a stale read of the stream before, the relay's pending floor is %+v, want the next stream's, at %d", view.pending, owed)
	}
	later, _ := storeAs(t, rig.relayRig, sessionID, "done-")
	standIn.reply(standIn.next(t, later), bus.RelayReplyDone)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 2})
	rig.relays.setOwned(false)
	testwait.Until(t, "the relay's receipts to end", func() (int, bool) {
		pending := rig.relays.lines.pending()
		return pending, pending == 0
	})
	var sent []string
	for _, report := range reportsOn(t, rig.harness.client, receiptReports) {
		sent = append(sent, report.DedupeKey)
	}
	if !slices.Equal(sent, []string{receipt}) {
		t.Errorf("the relay sent the role receipts %q, want the owed one, %q", sent, receipt)
	}
}
