package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/metrics/metricstest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func outcomeSeries(outcome string) string {
	return deliveryOutcomesMetric + `{outcome="` + outcome + `"}`
}

func refusalSeries(reason string) string {
	return deliveryRefusalsMetric + `{reason="` + reason + `"}`
}

func expirySeries[R ~string](reason R) string {
	return deliveryExpiriesMetric + `{reason="` + string(reason) + `"}`
}

func owedSeries(state string) string {
	return owedOldestMetric + `{recipient_state="` + state + `"}`
}

func seriesValue(t *testing.T, met *metrics.Registry, series string) float64 {
	t.Helper()
	name, _, _ := strings.Cut(series, "{")
	text := string(met.Text(name))
	if value, ok := bodySeriesValue(text, series); ok {
		return value
	}
	t.Fatalf("%s is not served:\n%s", series, text)
	return 0
}

func bodySeriesValue(body, series string) (float64, bool) {
	for line := range strings.Lines(body) {
		key, value, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || key != series {
			continue
		}
		parsed, err := strconv.ParseFloat(value, 64)
		return parsed, err == nil
	}
	return 0, false
}

type outcomeCounts map[string]float64

func (want outcomeCounts) mismatches(t *testing.T, met *metrics.Registry) string {
	t.Helper()
	var wrong []string
	for _, series := range slices.Sorted(func(yield func(string) bool) {
		for series := range want {
			if !yield(series) {
				return
			}
		}
	}) {
		if got := seriesValue(t, met, series); got != want[series] {
			wrong = append(wrong, fmt.Sprintf("%s = %g, want %g", series, got, want[series]))
		}
	}
	return strings.Join(wrong, "; ")
}

func requireCounts(t *testing.T, met *metrics.Registry, want outcomeCounts) {
	t.Helper()
	if wrong := want.mismatches(t, met); wrong != "" {
		t.Fatal(wrong)
	}
}

func awaitCounts(t *testing.T, met *metrics.Registry, want outcomeCounts) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the delivery series to read %v", want), func() (string, bool) {
		wrong := want.mismatches(t, met)
		return wrong, wrong == ""
	})
}

func countOutcomes(rig *relayRig) *metrics.Registry {
	met := metrics.New()
	outcomes := newDeliveryOutcomes(met)
	rig.deps.consumers.outcomes = outcomes
	outcomes.follow(rig.relays)
	return met
}

type outcomeRig struct {
	*relayRig
	met  *metrics.Registry
	fake *clocktest.Fake
}

func newOutcomeRig(t *testing.T, sessionOptions ...session.SessionRegistryOption) *outcomeRig {
	t.Helper()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax, sessionOptions...)
	return outcomeRigOver(rig)
}

func newEdgeOutcomeRig(t *testing.T) *outcomeRig {
	t.Helper()
	return outcomeRigOver(newRelayRigUnownedAs(t, relayPauseFirst, relayPauseMax, testEdgeGrant(t, metrics.New())))
}

func outcomeRigOver(rig *relayRig) *outcomeRig {
	met := countOutcomes(rig)
	fake := clocktest.New(time.Now())
	rig.relays.clock = fake
	return &outcomeRig{relayRig: rig, met: met, fake: fake}
}

func newOutcomeRigOnAStillBus(t *testing.T, url, deliveryURL string) *outcomeRig {
	t.Helper()
	still := []bus.ConnectOption{bus.WithClock(heldToTheGiveUpOn(t, clocktest.Held()))}
	return outcomeRigOver(startUnownedRelayRig(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, deliveryURL, nil, still), url, nil))
}

func startOutcomeRig(t *testing.T) *outcomeRig {
	t.Helper()
	rig := newOutcomeRig(t)
	rig.relays.setOwned(true)
	return rig
}

func (r *outcomeRig) register(t *testing.T, sessionID string) {
	t.Helper()
	r.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
}

func storeAs(t *testing.T, rig *relayRig, sessionID, prefix string) (contracts.Envelope, uint64) {
	t.Helper()
	subject := contracts.LegacyAgentSubject(sessionID)
	item := listenerTestEnvelope(subject, "outcome-"+id.New())
	item.EventID = prefix + id.New()
	ack, err := rig.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store a message on %s: %v", subject, err)
	}
	return item, ack.Sequence
}

func storePRIVEvent(t *testing.T, rig *relayRig, sessionID, prefix string) contracts.Envelope {
	t.Helper()
	own := contracts.LegacyAgentSubject(sessionID)
	item := readdressed(t, "owner route: PRIV's issue event", sessionID)
	item.EventID = prefix + id.New()
	if _, err := rig.harness.client.JS().Publish(own, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatalf("store PRIV's event on %s: %v", own, err)
	}
	return item
}

func ownerRouteFrame(t *testing.T, project, sessionID string) []byte {
	t.Helper()
	return marshalListenerEnvelope(t, readdressed(t, "owner route: "+project+"'s issue event", sessionID))
}

func answerByPrefix(frame relayedFrame) []string {
	switch {
	case strings.HasPrefix(frame.item.EventID, "done-"):
		return answerDone(frame)
	case strings.HasPrefix(frame.item.EventID, "open-"):
		return []string{bus.RelayReplyReceived}
	case strings.HasPrefix(frame.item.EventID, "complete-"):
		return []string{bus.RelayReplyDone}
	}
	return nil
}

type relayView struct {
	id, owner                string
	started, reading         bool
	restarted                bool
	boundary, priorDelivered uint64
	open, sends              int
	identities, kept         []uint64
	done                     []seqRange
	pending                  relayConsumerFloor
	generation               time.Time
}

func (v relayView) empty() bool { return len(v.identities) == 0 && len(v.kept) == 0 }

func viewOf(record *relayRecord) relayView {
	view := relayView{id: record.id, started: record.started, reading: record.endFloorRead != nil,
		open: record.open, pending: record.pending, generation: record.consumer.created}
	for _, position := range record.positions {
		view.boundary = max(view.boundary, position.boundary)
		view.priorDelivered = max(view.priorDelivered, position.priorDelivered)
	}
	if record.owner != nil {
		view.owner, view.restarted = record.owner.id, record.owner.restartedAt.Load() != 0
	}
	for key, identity := range record.identities {
		if identity.phase.settled() {
			view.kept = append(view.kept, key.seq)
			continue
		}
		view.identities = append(view.identities, key.seq)
		view.sends += identity.sends
	}
	slices.Sort(view.identities)
	slices.Sort(view.kept)
	for _, done := range record.done {
		view.done = append(view.done, done.all...)
	}
	return view
}

func (r *outcomeRig) relayOf(sessionID string) (relayView, bool) {
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	for record := range r.relays.records {
		if record.sessionID == sessionID && !record.ending {
			return viewOf(record), true
		}
	}
	return relayView{}, false
}

func (r *outcomeRig) relayIDs(sessionID string) []string {
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	var ids []string
	for record := range r.relays.records {
		if record.sessionID == sessionID {
			ids = append(ids, record.id)
		}
	}
	return ids
}

func (r *outcomeRig) awaitRelay(t *testing.T, sessionID, what string, holds func(relayView) bool) relayView {
	t.Helper()
	return testwait.Until(t, "the relay of "+sessionID+" to "+what, func() (relayView, bool) {
		view, ok := r.relayOf(sessionID)
		return view, ok && holds(view)
	})
}

func (r *outcomeRig) awaitStarted(t *testing.T, sessionID string) relayView {
	t.Helper()
	return r.awaitRelay(t, sessionID, "start its consumer", func(view relayView) bool { return view.started })
}

func (r *outcomeRig) restartedView(t *testing.T, standIn *sessionStandIn, sessionID, registration string) relayView {
	t.Helper()
	before, _ := r.relayOf(sessionID)
	awaitSessionConsumerStored(t, r.harness.client.Conn, sessionID)
	r.subscribe(t, registration)
	r.awaitRelay(t, sessionID, "start its consumer in another run", func(view relayView) bool { return view.owner != before.owner && view.restarted })
	relayPassedTo(t, r.relayRig, standIn, sessionID)
	view, _ := r.relayOf(sessionID)
	return view
}

func (r *outcomeRig) streamRemoved(t *testing.T, seq uint64) {
	t.Helper()
	streamID, err := r.relays.cfg.client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	r.relays.presenceRemoved(streamID, seq)
}

func relayPassedTo(t *testing.T, rig *relayRig, standIn *sessionStandIn, sessionID string) {
	t.Helper()
	item, seq := storeAs(t, rig, sessionID, "passed-")
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, item)
	standIn.reply(frame, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, sessionID, seq)
}

func (r *relayRig) runOf(t *testing.T, frame relayedFrame) *relayRun {
	t.Helper()
	token := frame.msg.Reply[strings.LastIndexByte(frame.msg.Reply, '.')+1:]
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	if held := r.relays.frames[token]; held != nil {
		return held.run
	}
	t.Fatalf("the relay holds no frame of token %s", token)
	return nil
}

func (r *relayRig) ownerOf(t *testing.T, sessionID string) *relayRun {
	t.Helper()
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	for record := range r.relays.records {
		if record.sessionID == sessionID && !record.ending && record.owner != nil {
			return record.owner
		}
	}
	t.Fatalf("no relay of %s holds a run", sessionID)
	return nil
}

func (r *outcomeRig) relayIDOf(run *relayRun) string {
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	return run.relay.id
}

func awaitEnded(t *testing.T, run *relayRun) {
	t.Helper()
	testwait.Receive(t, "the run of "+run.sessionID+" to return", run.done)
}

func (r *outcomeRig) openReceipt(t *testing.T, sessionID string) (*sessionStandIn, relayedFrame) {
	t.Helper()
	standIn := startSessionStandIn(t, r.url, sessionID, answerByPrefix)
	r.register(t, sessionID)
	r.awaitStarted(t, sessionID)
	item, _ := storeAs(t, r.relayRig, sessionID, "open-")
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, item)
	r.awaitRelay(t, sessionID, "hold one open receipt of a message it counted sent once", func(view relayView) bool { return view.open == 1 && view.sends == 1 })
	return standIn, frames[0]
}

func (r *outcomeRig) pauseOn(t *testing.T, standIn *sessionStandIn, sessionID string) (relayedFrame, time.Time) {
	t.Helper()
	standIn.silent.Store(true)
	item, _ := storeAs(t, r.relayRig, sessionID, "silent-")
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, item)
	awaitSessionConsumerStored(t, testnats.Connect(t, r.url), sessionID)
	expireReceiptWait(t, r.fake)
	deadline := r.fake.Now().Add(relayPauseFirst)
	r.fake.AwaitArmedAt(t, "the relay's pause backoff in waitPause", deadline)
	return frames[0], deadline
}

const pauseFollowedTopic = "notifications.dispatch.issue.REWOUND.comment"

func (r *outcomeRig) followDuringPause(t *testing.T, sessionID string, topics ...string) {
	t.Helper()
	r.subscribe(t, consumerRegistration(sessionID, "epoch-1", topics...))
}

func (r *outcomeRig) tokenHeld(frame relayedFrame) (live, kept bool) {
	token := frame.msg.Reply[strings.LastIndexByte(frame.msg.Reply, '.')+1:]
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	_, live = r.relays.frames[token]
	_, kept = r.relays.forgotten[token]
	return live, kept
}

// A send counts sent and no receipt; the session's first received counts received once, a second
// received counts nothing, and its done counts done once. Rows 1 and 2 of the identity table.
func TestADeliveryIsCountedOnlyOnTheSessionsReceipt(t *testing.T) {
	t.Parallel()
	rig := startOutcomeRig(t)
	const sessionID = "ses_outcome_receipt"
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.register(t, sessionID)
	rig.awaitStarted(t, sessionID)
	item, _ := storeAs(t, rig.relayRig, sessionID, "manual-")
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, item)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): 1, awaitingReceiptMetric: 1})
	requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 0, outcomeSeries(outcomeDone): 0, handoverReceiptsMetric: 0, openReceiptsMetric: 0})

	standIn.reply(frames[0], bus.RelayReplyReceived)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 1, openReceiptsMetric: 1, awaitingReceiptMetric: 0})
	standIn.reply(frames[0], bus.RelayReplyReceived)
	standIn.reply(frames[0], bus.RelayReplyDone)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 1})
	requireCounts(t, rig.met, outcomeCounts{
		outcomeSeries(outcomeSent): 1, outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeRedelivered): 0, outcomeSeries(outcomeNak): 0,
		handoverReceiptsMetric: 0, openReceiptsMetric: 0, awaitingReceiptMetric: 0, openReceiptsTotalMetric: 0,
	})
}

// A done with no received before it is the session's receipt and its completion, each once.
func TestADoneWithNoReceivedIsOneReceipt(t *testing.T) {
	t.Parallel()
	rig := startOutcomeRig(t)
	const sessionID = "ses_outcome_done_alone"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	rig.register(t, sessionID)
	rig.awaitStarted(t, sessionID)
	item, _ := storeAs(t, rig.relayRig, sessionID, "complete-")
	requireFrames(t, standIn.receive(t, 1), item)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 1})
	requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 1, handoverReceiptsMetric: 0, openReceiptsMetric: 0, awaitingReceiptMetric: 0})
}

// A session's nak counts nak, and the copy the server sends after it counts in that nak and not as
// a redelivery, though its delivery count reads 2; its receipt counts once.
func TestANakedRetryIsNoRedelivery(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	rig.relays.nakDelay = 20 * time.Millisecond
	rig.relays.setOwned(true)
	const sessionID = "ses_outcome_nak"
	var naked atomic.Bool
	standIn := startSessionStandIn(t, rig.url, sessionID, func(frame relayedFrame) []string {
		if naked.CompareAndSwap(false, true) {
			return []string{bus.RelayReplyNak}
		}
		return answerDone(frame)
	})
	rig.register(t, sessionID)
	rig.awaitStarted(t, sessionID)
	item, _ := storeAs(t, rig.relayRig, sessionID, "nak-")
	frames := standIn.receive(t, 2)
	for _, frame := range frames {
		if frame.item.EventID != item.EventID {
			t.Fatalf("the session was sent %s, want the copies of %s", frame.item.EventID, item.EventID)
		}
	}
	if got := frames[1].msg.Header.Get(bus.RelayHeaderDelivered); got != "2" {
		t.Fatalf("the copy after the nak carries %s %q, want 2", bus.RelayHeaderDelivered, got)
	}
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 1})
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): 2})
	requireCounts(t, rig.met, outcomeCounts{
		outcomeSeries(outcomeNak): 1, outcomeSeries(outcomeRedelivered): 0, outcomeSeries(outcomeReceived): 1, handoverReceiptsMetric: 0,
	})
}

// A relay's first receipt of a message at or below its boundary H, the stream's last sequence its
// first start read, counts apart as a receipt after a hand-over and not as received. The first copy
// counts as a redelivery only where the message is at or below what the consumer had delivered
// before the start (PriorDelivered): the session whose consumer delivered its message once before
// the relay started counts one, and the one whose consumer delivered nothing counts none.
func TestAReceiptAtOrBelowTheHandOverSequenceCountsApart(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	const fresh, delivered = "ses_outcome_handover_fresh", "ses_outcome_handover_delivered"
	freshIn := startSessionStandIn(t, rig.url, fresh, answerByPrefix)
	deliveredIn := startSessionStandIn(t, rig.url, delivered, answerByPrefix)
	rig.register(t, fresh)
	rig.register(t, delivered)
	freshItem, freshSeq := storeAs(t, rig.relayRig, fresh, "done-")
	deliveredItem, deliveredSeq := storeAs(t, rig.relayRig, delivered, "done-")
	ctx := testwait.Context(t)
	pull, err := rig.consumers.Pull(ctx, delivered, fixedConsumerName(t, delivered))
	if err != nil {
		t.Fatalf("pull the consumer of %s: %v", delivered, err)
	}
	if msg, err := pull.Next(ctx); err != nil || msg.StreamSeq != deliveredSeq {
		t.Fatalf("the test's pull of %s took %d (%v), want %d", delivered, msg.StreamSeq, err, deliveredSeq)
	}
	pull.Stop()
	awaitAckState(t, rig.consumers, delivered, 1, 0)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, delivered)

	rig.relays.setOwned(true)
	requireFrames(t, freshIn.receive(t, 1), freshItem)
	requireFrames(t, deliveredIn.receive(t, 1), deliveredItem)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 2})
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): 2, outcomeSeries(outcomeRedelivered): 1})
	requireCounts(t, rig.met, outcomeCounts{handoverReceiptsMetric: 2, outcomeSeries(outcomeReceived): 0})
	if view, _ := rig.relayOf(fresh); view.boundary < freshSeq || view.priorDelivered >= freshSeq {
		t.Fatalf("the relay of %s reads boundary %d and prior delivered %d, want the boundary at or above %d and the prior position below it", fresh, view.boundary, view.priorDelivered, freshSeq)
	}
	if view, _ := rig.relayOf(delivered); view.boundary < deliveredSeq || view.priorDelivered < deliveredSeq {
		t.Fatalf("the relay of %s reads boundary %d and prior delivered %d, want both at or above %d", delivered, view.boundary, view.priorDelivered, deliveredSeq)
	}
}

// A run that a registration of a new epoch replaces leaves the relay to the run that replaced it:
// the new run sends the message whose receipt the first took again, as delivery 1, on the consumer
// it kept, and the session's received counts nothing more, as received or as a receipt after a
// hand-over; the copy is a redelivery, and the open receipt stays open, counted by no end.
func TestANewRunOfTheSameRelayCountsNoSecondReceipt(t *testing.T) {
	t.Parallel()
	rig := startOutcomeRig(t)
	const sessionID = "ses_outcome_new_run"
	standIn, first := rig.openReceipt(t, sessionID)
	firstRun := rig.runOf(t, first)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)

	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	again := standIn.receive(t, 1)
	requireFrames(t, again, first.item)
	if got := again[0].msg.Header.Get(bus.RelayHeaderDelivered); got != "1" {
		t.Fatalf("the replacing run's copy carries %s %q, want 1: a restart that has it put back numbers it anew", bus.RelayHeaderDelivered, got)
	}
	secondRun := rig.runOf(t, again[0])
	if secondRun == firstRun || rig.relayIDOf(secondRun) != rig.relayIDOf(firstRun) {
		t.Fatalf("the copy went out on run %s of relay %s, want another run of the first run's relay %s", secondRun.id, rig.relayIDOf(secondRun), rig.relayIDOf(firstRun))
	}
	marker, _ := storeAs(t, rig.relayRig, sessionID, "done-")
	requireFrames(t, standIn.receive(t, 1), marker)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 1})
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): 3, outcomeSeries(outcomeRedelivered): 1})
	requireCounts(t, rig.met, outcomeCounts{
		outcomeSeries(outcomeReceived): 2, handoverReceiptsMetric: 0, openReceiptsTotalMetric: 0, openReceiptsMetric: 1,
	})
}

// A relay's first start takes its boundary from the stream's end as its create read it, so a message
// that is stored after that read, before the restart puts its resume record back, was handed to no
// relay. Control: a boundary at that record.
func TestAMessageStoredWhileAStartMakesTheConsumerAgainIsNoReceiptAfterAHandOver(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	const sessionID = "ses_outcome_stored_in_start"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	rig.register(t, sessionID)
	held, heldSeq := storeAs(t, rig.relayRig, sessionID, "done-")
	pullAsAnEndedListener(t, rig.relayRig, sessionID, heldSeq)
	leavePullRequest(t, rig.relayRig, sessionID)

	consumers, stored := rig.deps.consumers.consumers, make(chan contracts.Envelope, 1)
	consumers.SetCreateFault(func(string) error {
		consumers.SetCreateFault(nil)
		later, _ := storeAs(t, rig.relayRig, sessionID, "done-")
		stored <- later
		return nil
	})
	rig.relays.setOwned(true)
	later := testwait.Receive(t, "the relay's first start to come to its create", stored)
	requireFrames(t, standIn.receive(t, 2), held, later)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 2})
	requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 1, handoverReceiptsMetric: 1})
}

// A pass that a pause ends leaves the run, and the relay: the session's registration with the
// same epoch wakes the paused run into its probe at once, which sends the frame it paused on again
// under that frame's token, and the session's received to the probe takes the run into a new pass,
// which sends the message whose receipt the run took again, and its received counts nothing more.
func TestANewPassOfTheSameRunCountsNoSecondReceipt(t *testing.T) {
	t.Parallel()
	rig := startOutcomeRig(t)
	const sessionID = "ses_outcome_new_pass"
	standIn, first := rig.openReceipt(t, sessionID)
	firstRun := rig.runOf(t, first)
	unanswered, _ := rig.pauseOn(t, standIn, sessionID)
	standIn.silent.Store(false)

	rig.register(t, sessionID)
	probe := standIn.receive(t, 1)
	requireFrames(t, probe, unanswered.item)
	if probe[0].msg.Reply != unanswered.msg.Reply {
		t.Fatalf("the registration's probe went out under reply %s, want the paused frame's %s", probe[0].msg.Reply, unanswered.msg.Reply)
	}
	standIn.reply(probe[0], bus.RelayReplyReceived)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 2})
	frames := standIn.receive(t, 2)
	requireFrames(t, frames, first.item, unanswered.item)
	if rig.runOf(t, frames[0]) != firstRun {
		t.Fatal("the copy after the probe went out on another run, want the paused run's new pass")
	}
	marker, _ := storeAs(t, rig.relayRig, sessionID, "done-")
	requireFrames(t, standIn.receive(t, 1), marker)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 1})
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): 6, outcomeSeries(outcomeRedelivered): 3})
	requireCounts(t, rig.met, outcomeCounts{
		outcomeSeries(outcomeReceived): 3, handoverReceiptsMetric: 0, openReceiptsTotalMetric: 0, openReceiptsMetric: 2,
	})
	requireRewinds(t, rig.relayRig, sessionID, relayRewindReply.String())
}

// A paused run's rewind recreates the consumer, on which a pull request waits (leavePullWaiting), of
// a relay that sent two messages above its
// boundary, the first unanswered and the second received: the pause keeps the first as its probe,
// and the session's registration of a new topic, with no reply to it, finds the probe's filter
// changed (followDuringPause). The recreation raises the boundary above both, and both come again
// numbered delivery 1. Both copies are redeliveries; the second message's receipt counted as
// received before the recreation, and its second received counts nothing; the first's first
// receipt, after the recreation, counts as a receipt after a hand-over.
func TestAPausedRelayCountsASecondDeliveryNumberedOneWithoutASecondReceipt(t *testing.T) {
	t.Parallel()
	rig := startOutcomeRig(t)
	const sessionID = "ses_outcome_paused"
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.register(t, sessionID)
	first := rig.awaitStarted(t, sessionID)
	rig.answerFirst(t, standIn, sessionID)
	unanswered, unansweredSeq := storeAs(t, rig.relayRig, sessionID, "manual-")
	answered, answeredSeq := storeAs(t, rig.relayRig, sessionID, "manual-")
	frames := standIn.receive(t, 2)
	requireFrames(t, frames, unanswered, answered)
	if unansweredSeq <= first.boundary {
		t.Fatalf("the messages are at %d and %d, want both above the first start's boundary %d", unansweredSeq, answeredSeq, first.boundary)
	}
	standIn.reply(frames[1], bus.RelayReplyReceived)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 2})

	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	expireReceiptWait(t, rig.fake)
	deadline := rig.fake.Now().Add(relayPauseFirst)
	rig.fake.AwaitArmedAt(t, "the relay's pause backoff in waitPause", deadline)
	leavePullWaiting(t, rig.harness.client.Conn, sessionID)
	rig.followDuringPause(t, sessionID, pauseFollowedTopic)
	for _, item := range []contracts.Envelope{unanswered, answered} {
		copied := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{copied}, item)
		if got := copied.msg.Header.Get(bus.RelayHeaderDelivered); got != "1" {
			t.Fatalf("the copy of %s after the recreation carries %s %q, want 1", copied.item.EventID, bus.RelayHeaderDelivered, got)
		}
		standIn.reply(copied, bus.RelayReplyReceived)
		standIn.reply(copied, bus.RelayReplyDone)
	}
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 3})
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeRedelivered): 2, outcomeSeries(outcomeSent): 5})
	requireCounts(t, rig.met, outcomeCounts{
		outcomeSeries(outcomeReceived): 2, handoverReceiptsMetric: 1, openReceiptsMetric: 0, openReceiptsTotalMetric: 0,
	})
	if view, _ := rig.relayOf(sessionID); view.boundary < answeredSeq {
		t.Fatalf("after the recreation the relay's boundary is %d, want it at or above %d", view.boundary, answeredSeq)
	}
	requireRewinds(t, rig.relayRig, sessionID, relayRewindWakeFilterChanged.String())
}

func sessionClockRig(t *testing.T) (*outcomeRig, *stateClock) {
	t.Helper()
	clock := &stateClock{}
	return newOutcomeRig(t, session.WithSessionTTL(2*session.GoneHorizon), session.WithSessionClock(clock.Now)), clock
}

func lapse(rig *outcomeRig, clock *stateClock) {
	clock.advance(3 * session.GoneHorizon)
	rig.harness.sessions.PruneLapsed()
}

// A relay that ends counts the receipt it left open; a new relay of the session, whose boundary is
// the stream's last sequence at its own start, counts its first receipt of that message apart, as
// a receipt after a hand-over, and not as received.
func TestANewRelayCountsAnEarlierRelaysReceiptApart(t *testing.T) {
	t.Parallel()
	rig, clock := sessionClockRig(t)
	rig.relays.setOwned(true)
	const sessionID = "ses_outcome_new_relay"
	standIn, first := rig.openReceipt(t, sessionID)
	ended, _ := rig.relayOf(sessionID)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)

	lapse(rig, clock)
	awaitCounts(t, rig.met, outcomeCounts{openReceiptsTotalMetric: 1, openReceiptsMetric: 0})
	clock.advance(-3 * session.GoneHorizon)
	rig.register(t, sessionID)
	requireFrames(t, standIn.receive(t, 1), first.item)
	awaitCounts(t, rig.met, outcomeCounts{handoverReceiptsMetric: 1})
	requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 1, openReceiptsTotalMetric: 1, openReceiptsMetric: 1})
	if view, ok := rig.relayOf(sessionID); !ok || view.id == ended.id {
		t.Fatalf("the session's relay after the lapse is %+v, want a new relay apart from %s", view, ended.id)
	}
}

// A later start of one of the relay's runs that recreated the consumer raises the boundary to the
// stream's last sequence that start read: a message stored while the run paused, above the first
// start's boundary, and the unanswered frame the pause kept as its probe, are first received after
// the recreation of the paused run's rewind, which the session's registration of a new topic makes
// (followDuringPause) while a pull request waits (leavePullWaiting), and count as receipts after a
// hand-over.
func TestARecreationRaisesTheBoundary(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("the stream read after its create refused: %t", refused), func(t *testing.T) {
			t.Parallel()
			testARecreationRaisesTheBoundary(t, refused)
		})
	}
}

func testARecreationRaisesTheBoundary(t *testing.T, refused bool) {
	url := testnats.URL(t)
	stall := startSubjectStallRelay(t, url)
	rig := outcomeRigOver(relayRigOver(t, newSessionConsumerRigOn(t, relayRigClient(t, stall.relayed), url), url, relayPauseFirst, relayPauseMax, nil))
	rig.deps.consumers.consumerCounts = newSessionConsumerCounts(rig.met)
	_, logged := withRelayLog(t, rig)
	rig.relays.setOwned(true)
	const sessionID = "ses_outcome_recreation"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	rig.register(t, sessionID)
	first := rig.awaitStarted(t, sessionID)
	unanswered, _ := rig.pauseOn(t, standIn, sessionID)
	late, lateSeq := storeAs(t, rig.relayRig, sessionID, "silent-")
	if lateSeq <= first.boundary || unanswered.seq <= first.boundary {
		t.Fatalf("the messages are at %d and %d, want both above the first start's boundary %d", unanswered.seq, lateSeq, first.boundary)
	}

	refuse := func() {}
	if refused {
		refuse = refuseStreamReadAfterCreate(t, stall, rig.deps.consumers.consumers, testnats.Connect(t, url))
	}
	leavePullWaiting(t, rig.harness.client.Conn, sessionID)
	rig.followDuringPause(t, sessionID, pauseFollowedTopic)
	refuse()
	firstCopy := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{firstCopy}, unanswered.item)
	if view, _ := rig.relayOf(sessionID); view.boundary < lateSeq {
		t.Fatalf("after the recreation the relay's boundary is %d, want it raised to the stream's last sequence, at or above %d", view.boundary, lateSeq)
	}
	standIn.reply(firstCopy, bus.RelayReplyReceived)
	lateFrame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{lateFrame}, late)
	standIn.reply(lateFrame, bus.RelayReplyReceived)
	awaitCounts(t, rig.met, outcomeCounts{handoverReceiptsMetric: 2})
	requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 0, consumerRestartsMetric + `{reason="` + consumerRestartRedeliver + `"}`: 1})
	if records := relayRecordsIn(logged.String(), relayEventConsumerRecreated, map[string]any{"session_id": sessionID}); len(records) != 1 {
		t.Errorf("the recreation wrote %d consumer_recreated records, want one: %v", len(records), records)
	}
	requireRewinds(t, rig.relayRig, sessionID, relayRewindWakeFilterChanged.String())
}

var leaderlessStreamAnswer = []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`)

var leaderlessConsumerAnswer = []byte(`{"type":"io.nats.jetstream.api.v1.consumer_info_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`)

var anotherStreamAnswer = []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","created":"2001-01-01T00:00:00Z","config":{"metadata":{"` + bus.StreamIDMetadataKey + `":"another-stream"}},"state":{"first_seq":1,"last_seq":1}}`)

func refuseStreamReadAfterCreate(t *testing.T, stall *subjectStallRelay, consumers *bus.SessionConsumers, admin *natsgo.Conn) func() {
	t.Helper()
	const read = "$JS.API.STREAM.INFO." + bus.Stream
	stall.pass(`"subjects_filter"`)
	consumers.SetCreateFault(func(string) error {
		consumers.SetCreateFault(nil)
		stall.stallFirst(1, read)
		return nil
	})
	return func() {
		t.Helper()
		dropped := testwait.Next(t, "the restart to read the stream after its create", &stall.dropped, func(request droppedRequest) bool { return request.subject == read })
		answerDropped(t, admin, dropped, leaderlessStreamAnswer)
	}
}

func answerDropped(t *testing.T, admin *natsgo.Conn, dropped droppedRequest, answer []byte) {
	t.Helper()
	unheard, err := admin.SubscribeSync(admin.NewRespInbox())
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the server to have a listener for the answer to the withheld request", func() (int, bool) {
		if err := errors.Join(admin.PublishRequest(dropped.reply, unheard.Subject, answer), admin.FlushWithContext(testwait.Context(t))); err != nil {
			t.Fatalf("answer the withheld request: %v", err)
		}
		refused, _, err := unheard.Pending()
		if err != nil {
			t.Fatal(err)
		}
		for range refused {
			if _, err := unheard.NextMsgWithContext(testwait.Context(t)); !errors.Is(err, natsgo.ErrNoResponders) {
				t.Fatalf("the answer's own reply is %v, want no responders", err)
			}
		}
		return refused, refused == 0
	})
}

// A later start of one of the relay's runs that kept the consumer and found nothing unconfirmed
// leaves the boundary: a message
// stored while the run that replaced the first waited for its start, which no pull took, reaches
// the session after that start read a last sequence above the boundary, and its first receipt
// counts as received. The replacing run's start is held behind the session's lock, which the row
// takes, so the message is stored with no pull of the session's consumer standing.
func TestAKeptConsumerLeavesTheBoundary(t *testing.T) {
	t.Parallel()
	rig := startOutcomeRig(t)
	const sessionID = "ses_outcome_kept"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	rig.register(t, sessionID)
	first := rig.awaitStarted(t, sessionID)
	acked, ackedSeq := storeAs(t, rig.relayRig, sessionID, "done-")
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, acked)
	awaitAcked(t, rig.consumers, sessionID, ackedSeq)
	firstRun := rig.ownerOf(t, sessionID)

	unlock := rig.deps.consumers.locks.lock(sessionID)
	rig.relays.registered(sessionID, true, rig.deps.consumers.mark(), relayConsumerFloor{})
	awaitEnded(t, firstRun)
	rig.awaitRelay(t, sessionID, "take its replacing run", func(view relayView) bool { return view.owner != firstRun.id })
	held, heldSeq := storeAs(t, rig.relayRig, sessionID, "open-")
	unlock()

	requireFrames(t, standIn.receive(t, 1), held)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 2})
	requireCounts(t, rig.met, outcomeCounts{handoverReceiptsMetric: 0})
	if view, _ := rig.relayOf(sessionID); view.boundary != first.boundary || view.priorDelivered < ackedSeq || heldSeq <= first.boundary {
		t.Fatalf("after the kept start the relay reads boundary %d and prior delivered %d, want the first start's boundary %d below the held message's %d, and the kept consumer's delivery %d read",
			view.boundary, view.priorDelivered, first.boundary, heldSeq, ackedSeq)
	}
}

// A receipt is open from the moment the relay counts it until its completion: the gauge rises at
// the receipt and falls at the done, and the relay's end counts no open receipt for it.
func TestACompletedReceiptIsNotOpen(t *testing.T) {
	t.Parallel()
	rig := startOutcomeRig(t)
	const sessionID = "ses_outcome_completed"
	standIn, frame := rig.openReceipt(t, sessionID)
	requireCounts(t, rig.met, outcomeCounts{openReceiptsMetric: 1})
	run := rig.runOf(t, frame)
	standIn.reply(frame, bus.RelayReplyDone)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 1, openReceiptsMetric: 0})
	rig.relays.setOwned(false)
	awaitEnded(t, run)
	testwait.Until(t, "the relay of "+sessionID+" to end", func() ([]string, bool) {
		ids := rig.relayIDs(sessionID)
		return ids, len(ids) == 0
	})
	requireCounts(t, rig.met, outcomeCounts{openReceiptsTotalMetric: 0, openReceiptsMetric: 0})
}

type relayEndCase struct {
	rig       *outcomeRig
	clock     *stateClock
	gate      *loopGate
	sessionID string
	standIn   *sessionStandIn
	open      relayedFrame
}

type relayEndRow struct {
	name   string
	ends   bool
	lapses bool
	end    func(t *testing.T, c relayEndCase)
}

func returnRun(t *testing.T, c relayEndCase) {
	t.Helper()
	run := c.rig.runOf(t, c.open)
	_, deadline := c.rig.pauseOn(t, c.standIn, c.sessionID)
	name, _ := bus.SessionConsumerName(c.sessionID)
	if err := c.rig.harness.client.JS().DeleteConsumer(bus.Stream, name, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("delete the consumer of %s: %v", c.sessionID, err)
	}
	c.rig.fake.Set(deadline)
	outlastMissingConsumer(t, c.rig.fake, deadline)
	awaitEnded(t, run)
}

func ownCheckAfterPause(t *testing.T, c relayEndCase, change func()) {
	t.Helper()
	run := c.rig.runOf(t, c.open)
	_, deadline := c.rig.pauseOn(t, c.standIn, c.sessionID)
	change()
	c.rig.fake.Set(deadline)
	awaitEnded(t, run)
}

func moveElsewhere(t *testing.T, rig *outcomeRig, sessionID string) {
	t.Helper()
	entry, _ := rig.harness.sessions.Lookup(sessionID)
	entry.MachineID = "outcome-elsewhere"
	if err := rig.harness.sessions.Put(sessionID, entry); err != nil {
		t.Fatalf("move %s to another machine: %v", sessionID, err)
	}
}

func stopOutcomeRelays(t *testing.T, rig *outcomeRig) {
	t.Helper()
	stopRelays(t, rig.relayRig)
}

// Every way a run of a relay ends, each stating whether it ends the relay: a relay end counts its
// open receipt once and takes it off the gauge, and a run end that leaves the relay counts nothing
// and leaves the gauge. The cancel causes end the run while it pulls, which is the pull or publish
// whose context ended: not_ours, session_gone, listener_stopping and binding_lost end the relay,
// new_epoch does not. The run's own check of the session ends it for each answer it gives.
// restartFailed's relayEnded, for no consumer and for a refused grant, the edge's refused
// admission, a pause and a pull restart end no relay. A cache notice for a session with no run
// ends nothing and counts nothing. The binding's loss and the listener's stop each end a relay
// whose run returned at once and one whose run is live at its exit, once.
func TestARelayEndCountsItsOpenReceiptsAndARunEndDoesNot(t *testing.T) {
	t.Parallel()
	rows := relayEndRows()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := relayEndCase{sessionID: "ses_outcome_end_" + id.New()}
			if row.lapses {
				c.rig, c.clock = sessionClockRig(t)
			} else {
				c.rig = newOutcomeRig(t)
			}
			c.gate = newLoopGate(t, c.rig.relays)
			c.rig.relays.setOwned(true)
			c.standIn, c.open = c.rig.openReceipt(t, c.sessionID)
			before, _ := c.rig.relayOf(c.sessionID)
			row.end(t, c)
			requireRelayEnd(t, c.rig, c.sessionID, before.id, row.ends)
		})
	}
	relayEndRowsBeyondTheTable(t)
}

func relayEndRows() []relayEndRow {
	return []relayEndRow{
		{name: "not_ours: the session moved to another machine while the run pulled", ends: true,
			end: func(t *testing.T, c relayEndCase) {
				run := c.rig.runOf(t, c.open)
				moveElsewhere(t, c.rig, c.sessionID)
				awaitEnded(t, run)
			}},
		{name: "session_gone: the session's record lapsed while the run pulled", ends: true, lapses: true,
			end: func(t *testing.T, c relayEndCase) {
				run := c.rig.runOf(t, c.open)
				lapse(c.rig, c.clock)
				awaitEnded(t, run)
			}},
		{name: "new_epoch: a registration of a new epoch replaced the run", ends: false,
			end: func(t *testing.T, c relayEndCase) {
				run := c.rig.runOf(t, c.open)
				awaitSessionConsumerStored(t, c.rig.harness.client.Conn, c.sessionID)
				c.rig.subscribe(t, consumerRegistration(c.sessionID, "epoch-2"))
				awaitEnded(t, run)
				requireFrames(t, c.standIn.receive(t, 1), c.open.item)
			}},
		{name: "listener_stopping while the run is live", ends: true,
			end: func(t *testing.T, c relayEndCase) {
				run := c.rig.runOf(t, c.open)
				stopOutcomeRelays(t, c.rig)
				awaitEnded(t, run)
			}},
		{name: "binding_lost while the run is live", ends: true,
			end: func(t *testing.T, c relayEndCase) {
				run := c.rig.runOf(t, c.open)
				c.rig.relays.setOwned(false)
				awaitEnded(t, run)
			}},
		{name: "listener_stopping after the run returned", ends: true,
			end: func(t *testing.T, c relayEndCase) {
				returnRun(t, c)
				stopOutcomeRelays(t, c.rig)
			}},
		{name: "binding_lost after the run returned", ends: true,
			end: func(t *testing.T, c relayEndCase) {
				returnRun(t, c)
				c.rig.relays.setOwned(false)
			}},
		{name: "the run's own check answers not_ours", ends: true,
			end: func(t *testing.T, c relayEndCase) {
				ownCheckAfterPause(t, c, func() {
					c.gate.holdLoop(t, c.rig.relays)
					moveElsewhere(t, c.rig, c.sessionID)
				})
				awaitCounts(t, c.rig.met, outcomeCounts{openReceiptsTotalMetric: 1, openReceiptsMetric: 0})
				c.gate.release()
			}},
		{name: "the run's own check answers session_gone", ends: true, lapses: true,
			end: func(t *testing.T, c relayEndCase) {
				ownCheckAfterPause(t, c, func() { c.clock.advance(3 * session.GoneHorizon) })
			}},
		{name: "the run's own check answers binding_lost", ends: true,
			end: func(t *testing.T, c relayEndCase) {
				ownCheckAfterPause(t, c, func() { c.rig.relays.owned.Store(false) })
			}},
		{name: "restartFailed's relayEnded: the session has no consumer", ends: false, end: returnRun},
		{name: "a pause and the new pass after it", ends: false,
			end: func(t *testing.T, c relayEndCase) {
				unanswered, _ := c.rig.pauseOn(t, c.standIn, c.sessionID)
				c.rig.followDuringPause(t, c.sessionID, pauseFollowedTopic)
				requireFrames(t, c.standIn.receive(t, 2), c.open.item, unanswered.item)
			}},
	}
}

func relayEndRowsBeyondTheTable(t *testing.T) {
	t.Run("restartFailed's relayEnded: the grant refused", func(t *testing.T) {
		t.Parallel()
		rig := startOutcomeRig(t)
		refused := fmt.Errorf("the restart's call: %w", bus.ErrPublishDenied)
		if _, pull, outcome := rig.relays.restartFailed(context.Background(), &relayRun{sessionID: "ses_outcome_refused_grant"}, refused, false); pull != nil || outcome != relayEnded {
			t.Fatalf("restartFailed of a refused grant = %v, want relayEnded with no pull", outcome)
		}
		if relayEndedBy(relayCancelUnknown) {
			t.Fatal("a run that returns with no cause ends its relay, want the relay to stand for the next registration's run")
		}
	})

	t.Run("the edge's refused admission", func(t *testing.T) {
		t.Parallel()
		var met *metrics.Registry
		fake := clocktest.New(time.Now())
		edge := newEdgeRigServing(t, []string{"PRIV"}, func(relays *sessionRelays) {
			met = metrics.New()
			outcomes := newDeliveryOutcomes(met)
			relays.delivery.outcomes = outcomes
			outcomes.follow(relays)
			relays.clock = fake
		})
		rig := &outcomeRig{relayRig: edge.relayRig, met: met, fake: fake}
		const sessionID = "ses_outcome_end_admission"
		token := edge.personToken(sessionID, "PRIV")
		standIn := startSessionStandIn(t, edge.url, sessionID, answerByPrefix)
		requireStatus(t, edge.subscribe(t, token, sessionID), http.StatusOK, "the registration of "+sessionID)
		rig.awaitStarted(t, sessionID)
		item := storePRIVEvent(t, rig.relayRig, sessionID, "open-")
		frames := standIn.receive(t, 1)
		requireFrames(t, frames, item)
		before := rig.awaitRelay(t, sessionID, "hold one open receipt", func(view relayView) bool { return view.open == 1 })
		run := rig.runOf(t, frames[0])
		standIn.silent.Store(true)
		unanswered := storePRIVEvent(t, rig.relayRig, sessionID, "silent-")
		requireFrames(t, standIn.receive(t, 1), unanswered)
		awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
		expireReceiptWait(t, rig.fake)
		deadline := rig.fake.Now().Add(relayPauseFirst)
		rig.fake.AwaitArmedAt(t, "the relay's pause backoff in waitPause", deadline)
		rig.deps.consumers.admissions.prune(time.Now().Add(time.Hour), func(string) bool { return true })
		rig.fake.Set(deadline)
		awaitEnded(t, run)
		requireRelayEnd(t, rig, sessionID, before.id, false)
	})

	t.Run("a pull restart: the session-consumer connection reconnected", func(t *testing.T) {
		t.Parallel()
		_, url := testnats.Start(t)
		proxy := testnats.StartProxy(t, url)
		client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
		if err != nil {
			t.Fatalf("connect the listener: %v", err)
		}
		t.Cleanup(client.Close)
		consumerRig := newSessionConsumerRigWithConnections(t, client, url, proxy.URL(), nil, []bus.ConnectOption{bus.WithPromptReconnect()})
		rig := outcomeRigOver(startUnownedRelayRig(t, consumerRig, url, nil))
		rig.relays.setOwned(true)
		const sessionID = "ses_outcome_end_reconnect"
		standIn, open := rig.openReceipt(t, sessionID)
		before, _ := rig.relayOf(sessionID)
		awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
		awaitPulled(t, rig.consumers, []string{sessionID})
		proxy.Cut()
		proxy.Restore()
		testwait.Until(t, "the relay to log "+relayPullLost, func() (int, bool) {
			lost := len(linesIn(rig.harness.logs.String(), relayPullLost, map[string]any{"session_id": sessionID}))
			return lost, lost == 1
		})
		requireFrames(t, standIn.receive(t, 1), open.item)
		requireRelayEnd(t, rig, sessionID, before.id, false)
	})

	t.Run("a cache notice for a session with no run", func(t *testing.T) {
		t.Parallel()
		rig := startOutcomeRig(t)
		const sessionID = "ses_outcome_end_no_run"
		if err := rig.harness.sessions.Put(sessionID, session.SessionEntry{MachineID: "outcome-elsewhere", SelfSubscribed: true, Delivery: session.DeliveryConsumer, Projects: []string{}}); err != nil {
			t.Fatalf("register %s through another machine: %v", sessionID, err)
		}
		rig.openReceipt(t, "ses_outcome_end_after_no_run")
		if ids := rig.relayIDs(sessionID); len(ids) != 0 {
			t.Fatalf("a session of another machine holds relays %v here", ids)
		}
		requireCounts(t, rig.met, outcomeCounts{openReceiptsTotalMetric: 0, openReceiptsMetric: 1})
	})
}

func requireRelayEnd(t *testing.T, rig *outcomeRig, sessionID, relayID string, ends bool) {
	t.Helper()
	if ends {
		awaitCounts(t, rig.met, outcomeCounts{openReceiptsTotalMetric: 1, openReceiptsMetric: 0})
		if ids := rig.relayIDs(sessionID); slices.Contains(ids, relayID) {
			t.Fatalf("the ended relay %s still holds its record (%v)", relayID, ids)
		}
		return
	}
	requireCounts(t, rig.met, outcomeCounts{openReceiptsTotalMetric: 0, openReceiptsMetric: 1})
	view, ok := rig.relayOf(sessionID)
	if !ok || view.id != relayID || view.open != 1 {
		t.Fatalf("after the run's end the session's relay is %+v (%t), want relay %s holding its one open receipt", view, ok, relayID)
	}
}

// The binding's loss and the listener's stop each end a relay whose run had returned at once:
// no goroutine of it remains to finish it, and its open receipt counts once.
func TestAStopAllEndsARelayWhoseRunHadReturned(t *testing.T) {
	t.Parallel()
	for _, stop := range []struct {
		name string
		stop func(t *testing.T, rig *outcomeRig)
	}{
		{"the binding's loss", func(t *testing.T, rig *outcomeRig) { rig.relays.setOwned(false) }},
		{"the listener's stop", stopOutcomeRelays},
	} {
		t.Run(stop.name, func(t *testing.T) {
			t.Parallel()
			rig := startOutcomeRig(t)
			const sessionID = "ses_outcome_stop_returned"
			standIn, open := rig.openReceipt(t, sessionID)
			before, _ := rig.relayOf(sessionID)
			returnRun(t, relayEndCase{rig: rig, sessionID: sessionID, standIn: standIn, open: open})
			requireRelayEnd(t, rig, sessionID, before.id, false)
			stop.stop(t, rig)
			requireRelayEnd(t, rig, sessionID, before.id, true)
		})
	}
}

// The binding's loss and the listener's stop each end a relay whose run is live once, at the run's
// exit: its open receipt counts once, and not again.
func TestAStopAllEndsALiveRelayOnceAtItsRunsExit(t *testing.T) {
	t.Parallel()
	for _, stop := range []struct {
		name string
		stop func(t *testing.T, rig *outcomeRig)
	}{
		{"the binding's loss", func(t *testing.T, rig *outcomeRig) { rig.relays.setOwned(false) }},
		{"the listener's stop", stopOutcomeRelays},
	} {
		t.Run(stop.name, func(t *testing.T) {
			t.Parallel()
			rig := startOutcomeRig(t)
			const sessionID = "ses_outcome_stop_live"
			_, open := rig.openReceipt(t, sessionID)
			before, _ := rig.relayOf(sessionID)
			run := rig.runOf(t, open)
			stop.stop(t, rig)
			awaitEnded(t, run)
			requireRelayEnd(t, rig, sessionID, before.id, true)
		})
	}
}

// A relay its run's own check ended, the run returned, before the not-ours notice reached the
// loop: the session's registration then starts a new relay, with a new id and record, and its
// receipts count there; the ended relay's open receipt counts once. The loop is held from before
// the move until the run has returned (loopGate), so only the run's own check can end the relay.
func TestARunAfterItsRelayEndedStartsANewRelay(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	gate := newLoopGate(t, rig.relays)
	rig.relays.setOwned(true)
	const sessionID = "ses_outcome_after_end"
	standIn, open := rig.openReceipt(t, sessionID)
	ended, _ := rig.relayOf(sessionID)
	ownCheckAfterPause(t, relayEndCase{rig: rig, sessionID: sessionID, standIn: standIn, open: open},
		func() {
			gate.holdLoop(t, rig.relays)
			moveElsewhere(t, rig, sessionID)
		})
	awaitCounts(t, rig.met, outcomeCounts{openReceiptsTotalMetric: 1, openReceiptsMetric: 0})
	gate.release()

	standIn.silent.Store(false)
	rig.register(t, sessionID)
	view := rig.awaitRelay(t, sessionID, "start again", func(view relayView) bool { return view.started && view.id != ended.id })
	fresh, _ := storeAs(t, rig.relayRig, sessionID, "done-")
	for {
		if frame := testwait.Receive(t, "a frame of the new relay", standIn.frames); frame.item.EventID == fresh.EventID {
			break
		}
	}
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 1})
	requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 2, openReceiptsTotalMetric: 1})
	if after, _ := rig.relayOf(sessionID); after.id != view.id {
		t.Fatalf("the session's relay is %s, want the new relay %s", after.id, view.id)
	}
}

// A receipt for a frame whose token a forget dropped counts once through the relay's record, and
// answers the server nothing. A pause keeps the oldest unanswered frame as its probe and forgets
// the run's other frames, keeping their tokens (rememberProbe, keepForgottenLocked), and writes its
// forget record with cause pause naming the frames it forgot: a received and a done on the later
// frame's token count its receipt and its completion once, and the consumer still holds both
// messages for an ack.
func TestAReceiptForAForgottenTokenCountsOnceAndAcksNothing(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	_, lines := withRelayLog(t, rig)
	rig.relays.setOwned(true)
	const sessionID = "ses_outcome_forgotten"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	rig.register(t, sessionID)
	rig.awaitStarted(t, sessionID)
	rig.answerFirst(t, standIn, sessionID)
	probed, probedSeq := storeAs(t, rig.relayRig, sessionID, "silent-")
	probe := standIn.receive(t, 1)
	requireFrames(t, probe, probed)
	unanswered, _ := rig.pauseOn(t, standIn, sessionID)
	if live, kept := rig.tokenHeld(probe[0]); !live || kept {
		t.Fatalf("after the pause the probe's token is live %t and kept forgotten %t, want it live", live, kept)
	}
	if live, kept := rig.tokenHeld(unanswered); live || !kept {
		t.Fatalf("after the pause the later frame's token is live %t and kept forgotten %t, want it forgotten and kept", live, kept)
	}
	forgets := awaitRelayRecords(t, lines, relayEventForget, map[string]any{"session_id": sessionID}, 1)
	if len(forgets) != 1 || forgets[0]["cause"] != string(relayForgetPause) || !slices.Equal(recordSeqs(t, forgets[0]), []uint64{unanswered.seq}) {
		t.Fatalf("the pause wrote the forget records %v, want one of cause pause naming %d alone", forgets, unanswered.seq)
	}

	standIn.reply(unanswered, bus.RelayReplyReceived)
	standIn.reply(unanswered, bus.RelayReplyDone)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 2})
	requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 2, openReceiptsMetric: 0, awaitingReceiptMetric: 1})
	awaitAckState(t, rig.consumers, sessionID, 2, probedSeq-1)
}

// A session naks each copy of a frame it was sent under one reply subject, as a pause's probe
// resends its frame under the subject that frame first went out under, so a token a forget dropped
// can be naked more than once: its first nak counts the session's nak and a later one counts
// nothing (relayTokenSettled). The done the session sends after both naks, on the same
// connection, counts the message's receipt and completion once, so the relay read both naks first.
func TestANakRepeatedOnAForgottenTokenCountsOneNak(t *testing.T) {
	t.Parallel()
	rig := startOutcomeRig(t)
	const sessionID = "ses_outcome_forgotten_nak"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	rig.register(t, sessionID)
	rig.awaitStarted(t, sessionID)
	rig.answerFirst(t, standIn, sessionID)
	probed, _ := storeAs(t, rig.relayRig, sessionID, "silent-")
	requireFrames(t, standIn.receive(t, 1), probed)
	unanswered, _ := rig.pauseOn(t, standIn, sessionID)
	if live, kept := rig.tokenHeld(unanswered); live || !kept {
		t.Fatalf("after the pause the later frame's token is live %t and kept forgotten %t, want it forgotten and kept", live, kept)
	}

	standIn.reply(unanswered, bus.RelayReplyNak)
	standIn.reply(unanswered, bus.RelayReplyNak)
	standIn.reply(unanswered, bus.RelayReplyDone)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 2})
	requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeNak): 1, outcomeSeries(outcomeReceived): 2})
}

// The record keeps the reply tokens of a message's newest four copies a forget dropped, and none
// older (relayForgottenTokensKept): after five forgets of one message, a done on its oldest copy's
// token, which would be its receipt and its completion, counts nothing, and a received on its
// newest forgotten copy's token counts the receipt once. The done after it counts the completion
// and answers the server nothing.
func TestAReplyOnACopyOlderThanTheNewestFourForgottenCountsNothing(t *testing.T) {
	t.Parallel()
	rig := startOutcomeRig(t)
	const sessionID = "ses_outcome_forgotten_bound"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	rig.register(t, sessionID)
	rig.awaitStarted(t, sessionID)
	unanswered, _ := rig.pauseOn(t, standIn, sessionID)
	copies := []relayedFrame{unanswered}
	var topics []string
	backoff := relayPauseFirst
	for len(copies) <= 5 {
		topics = append(topics, fmt.Sprintf("notifications.dispatch.issue.REWOUND%d.comment", len(copies)))
		rig.followDuringPause(t, sessionID, topics...)
		again := standIn.receive(t, 1)
		requireFrames(t, again, unanswered.item)
		copies = append(copies, again[0])
		if len(copies) > 5 {
			break
		}
		expireReceiptWait(t, rig.fake)
		backoff = min(2*backoff, relayPauseMax)
		rig.fake.AwaitArmedAt(t, "the relay's pause backoff in waitPause", rig.fake.Now().Add(backoff))
	}
	forgotten, current := copies[:5], copies[5]
	kept := make([]bool, len(forgotten))
	for i, copied := range forgotten {
		_, kept[i] = rig.tokenHeld(copied)
	}
	if want := []bool{false, true, true, true, true}; !slices.Equal(kept, want) {
		t.Fatalf("after five forgets the tokens of the message's forgotten copies, oldest first, are kept %v, want %v", kept, want)
	}
	if live, _ := rig.tokenHeld(current); !live {
		t.Fatal("the copy the last restart sent is not live")
	}
	requireRewinds(t, rig.relayRig, sessionID, slices.Repeat([]string{relayRewindWakeFilterChanged.String()}, 5)...)

	oldest, newest := forgotten[0], forgotten[len(forgotten)-1]
	standIn.reply(oldest, bus.RelayReplyDone)
	standIn.reply(newest, bus.RelayReplyReceived)
	awaitCounts(t, rig.met, outcomeCounts{handoverReceiptsMetric: 1, openReceiptsMetric: 1})
	requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 0, outcomeSeries(outcomeReceived): 0, awaitingReceiptMetric: 0})
	standIn.reply(newest, bus.RelayReplyDone)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 1, openReceiptsMetric: 0})
	requireCounts(t, rig.met, outcomeCounts{handoverReceiptsMetric: 1, outcomeSeries(outcomeReceived): 0})
	awaitAckState(t, rig.consumers, sessionID, 1, unanswered.seq-1)
}

// A paused run's probe keeps the reply token of the frame it paused on live across the pause and
// each resend: every resend, the backoff's and the one a plain reconnect earns at once, a
// registration of the same epoch with the same topics, sends the stored message again under that
// token (probeNATS), counts one copy sent and one redelivered, and counts no receipt. The consumer
// stays the one the run pulled, and no resend leaves the probe. The plain reconnect starts no new
// run and no new pass: the run that paused still holds the relay, and the relay log holds the
// relay's one relay_start and no run_replaced. The session's received on the probe's token, the
// one the frame was first sent under, counts the receipt once and takes the run to the full
// restart.
func TestAPauseProbeKeepsItsTokenLiveAndCountsEachResend(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	_, lines := withRelayLog(t, rig)
	rig.relays.setOwned(true)
	const sessionID = "ses_outcome_probe"
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.register(t, sessionID)
	rig.awaitStarted(t, sessionID)
	consumer := rig.sessionConsumer(t, sessionID)
	paused, backoff := rig.pauseOn(t, standIn, sessionID)
	pausedRun := rig.runOf(t, paused)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): 1})
	if live, kept := rig.tokenHeld(paused); !live || kept {
		t.Fatalf("after the pause the probe's token is live %t and kept forgotten %t, want it live", live, kept)
	}

	pause := relayPauseFirst
	for resend := 1; resend <= 3; resend++ {
		if resend < 3 {
			rig.fake.Set(backoff)
		} else {
			rig.register(t, sessionID)
		}
		again := standIn.receive(t, 1)
		requireFrames(t, again, paused.item)
		if again[0].msg.Reply != paused.msg.Reply {
			t.Fatalf("resend %d went out under reply %s, want the paused frame's %s", resend, again[0].msg.Reply, paused.msg.Reply)
		}
		awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): float64(1 + resend), outcomeSeries(outcomeRedelivered): float64(resend)})
		requireCounts(t, rig.met, outcomeCounts{awaitingReceiptMetric: 1, outcomeSeries(outcomeReceived): 0, handoverReceiptsMetric: 0})
		if live, kept := rig.tokenHeld(paused); !live || kept {
			t.Fatalf("after resend %d the probe's token is live %t and kept forgotten %t, want it live", resend, live, kept)
		}
		expireReceiptWait(t, rig.fake)
		pause = min(2*pause, relayPauseMax)
		backoff = rig.fake.Now().Add(pause)
		rig.fake.AwaitArmedAt(t, "the relay's pause backoff after a resend", backoff)
	}
	requireSameConsumer(t, "the pause's resends", consumer, rig.sessionConsumer(t, sessionID))
	requireRewinds(t, rig.relayRig, sessionID)
	if owner := rig.ownerOf(t, sessionID); owner != pausedRun {
		t.Fatalf("after the plain reconnect run %s holds the relay, want the run that paused, %s", owner.id, pausedRun.id)
	}
	starts := relayRecordsIn(lines.String(), relayEventStart, map[string]any{"session_id": sessionID})
	replaced := relayRecordsIn(lines.String(), relayEventRunReplaced, map[string]any{"session_id": sessionID})
	if len(starts) != 1 || len(replaced) != 0 {
		t.Fatalf("after the plain reconnect the relay log holds relay starts %v and run replacements %v, want the relay's one start and none", starts, replaced)
	}

	standIn.reply(paused, bus.RelayReplyReceived)
	requireFrames(t, standIn.receive(t, 1), paused.item)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 1, awaitingReceiptMetric: 0, outcomeSeries(outcomeSent): 5, outcomeSeries(outcomeRedelivered): 4})
	requireRewinds(t, rig.relayRig, sessionID, relayRewindReply.String())
}

// A probe exit ends its relay for the reason its own lookup gave, though the session's entry
// changes before the finisher runs. Each row holds the relay loop (loopGate), so the loop hears
// none of the moves below, and moves the session to another machine just before the exit's
// lookup, so that lookup alone finds the session not this listener's: the settle before a
// rewind's (settleProbeBeforeRewind's wanted), once the session naked its probe and the settle
// waits out the nak's delay on the relay's clock; and the probe's own first lookup (probeNATS's
// wanted), once the pause backoff ended and the relay's check at the end of the pause found the
// session this listener's (beforeProbe). Where the relay has that reason and has not returned it
// (afterProbeLost), the session's entry names this machine again, so a lookup made then would
// find the session this listener's. The relay answers the finisher the deciding reason: the relay
// ends, its open receipt counted once, and its relay_end record names not_ours.
func TestAProbeExitEndsItsRelayForTheReasonItsOwnLookupGave(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		probeLookup bool
	}{
		{name: "the settle before a rewind", probeLookup: false},
		{name: "the probe's own lookup", probeLookup: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newOutcomeRig(t)
			log, lines := withRelayLog(t, rig)
			rig.relays.nakDelay = time.Second
			lost := make(chan relayCancelReason, 1)
			release := make(chan struct{})
			releaseOnce := sync.OnceFunc(func() { close(release) })
			t.Cleanup(releaseOnce)
			rig.relays.afterProbeLost = func(_ string, why relayCancelReason) {
				lost <- why
				<-release
			}
			probing := make(chan struct{}, 1)
			probeGoes := make(chan struct{})
			probeGoesOnce := sync.OnceFunc(func() { close(probeGoes) })
			t.Cleanup(probeGoesOnce)
			if row.probeLookup {
				rig.relays.beforeProbe = func(string) {
					probing <- struct{}{}
					<-probeGoes
				}
			}
			gate := newLoopGate(t, rig.relays)
			rig.relays.setOwned(true)
			const sessionID = "ses_outcome_probe_exit"
			standIn, open := rig.openReceipt(t, sessionID)
			before, _ := rig.relayOf(sessionID)
			run := rig.runOf(t, open)
			entry, _ := rig.harness.sessions.Lookup(sessionID)
			unanswered, backoff := rig.pauseOn(t, standIn, sessionID)

			naks := 0.0
			gate.holdLoop(t, rig.relays)
			if row.probeLookup {
				rig.fake.Set(backoff)
				testwait.Receive(t, "the probe to begin", probing)
				moveElsewhere(t, rig, sessionID)
				probeGoesOnce()
			} else {
				standIn.reply(unanswered, bus.RelayReplyNak)
				naks = 1
				nakUntil := rig.fake.Now().Add(rig.relays.nakDelay)
				rig.fake.AwaitArmedAt(t, "the settle's wait for the probe's nak delay", nakUntil)
				moveElsewhere(t, rig, sessionID)
				rig.fake.Set(nakUntil)
			}
			if why := testwait.Receive(t, "the exit's lookup to find the session moved", lost); why != relayCancelNotOurs {
				t.Fatalf("the exit's lookup answered %s, want %s", why, relayCancelNotOurs)
			}
			if err := rig.harness.sessions.Put(sessionID, entry); err != nil {
				t.Fatalf("move %s back to this machine: %v", sessionID, err)
			}
			if ours, why, _ := rig.relays.wanted(sessionID); !ours {
				t.Fatalf("a lookup of %s after its move back answers %s, want it this listener's", sessionID, why)
			}
			releaseOnce()
			awaitEnded(t, run)
			gate.release()
			requireRelayEnd(t, rig, sessionID, before.id, true)
			end := awaitRelayRecords(t, lines, relayEventEnd, map[string]any{"relay_id": before.id}, 1)[0]
			requireRecordIdentity(t, log, end)
			if end["cause"] != relayEndCause(relayCancelNotOurs) || recordNumber(t, end, "open_receipts") != 1 {
				t.Fatalf("the relay end %v, want cause %s and the one open receipt", end, relayEndCause(relayCancelNotOurs))
			}
			requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeNak): naks, outcomeSeries(outcomeReceived): 1})
		})
	}
}

type endOrder struct {
	rig        *outcomeRig
	gate       *loopGate
	sessionID  string
	relayID    string
	run        *relayRun
	standIn    *sessionStandIn
	unanswered relayedFrame
	backoff    time.Time
	probing    chan struct{}
	probeGoes  func()
	lost       chan relayCancelReason
	stopping   chan struct{}
}

func (o *endOrder) replaced(t *testing.T) string {
	t.Helper()
	return testwait.Until(t, "a new run to hold a relay of "+o.sessionID, func() (string, bool) {
		o.rig.relays.framesMu.Lock()
		defer o.rig.relays.framesMu.Unlock()
		for record := range o.rig.relays.records {
			if record.sessionID == o.sessionID && record.owner != nil && record.owner != o.run {
				return record.id, true
			}
		}
		return "", false
	})
}

func (o *endOrder) beginProbe(t *testing.T) {
	t.Helper()
	o.rig.fake.Set(o.backoff)
	testwait.Receive(t, "the probe to begin", o.probing)
}

func (o *endOrder) stopped(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the loop to stop the run of "+o.sessionID, func() bool {
		_, live := o.rig.relayOf(o.sessionID)
		return !live
	})
}

func (o *endOrder) requireLookup(t *testing.T, want relayCancelReason) {
	t.Helper()
	if ours, why, _ := o.rig.relays.wanted(o.sessionID); ours || why != want {
		t.Fatalf("a lookup of %s answers ours %t for %s, want %s", o.sessionID, ours, why, want)
	}
}

func (o *endOrder) requireAnswer(t *testing.T, want relayCancelReason) {
	t.Helper()
	if why := testwait.Receive(t, "the run's own lookup to answer", o.lost); why != want {
		t.Fatalf("the run answered %s, want %s", why, want)
	}
}

func (o *endOrder) stopListener(t *testing.T) {
	t.Helper()
	o.stopping = make(chan struct{})
	go func() {
		defer close(o.stopping)
		o.rig.relays.stop(context.Background())
	}()
	testwait.Eventually(t, "the listener's stop to cancel its relays", func() bool { return context.Cause(o.rig.relays.ctx) != nil })
}

// A run's end is decided once, by whichever of the run's own lookup of its session and a stop of
// the run records it first, for the cause it records: its own, or the listener's stop where the
// run's context already carries that cancel. The run and its relay end for that cause, whatever the
// other finds. Each lookup finds the session moved to another machine, not_ours, unless the binding
// is lost by then. The loop, held where a row must keep it from hearing the move (loopGate), stops
// the run for the cause its own pass finds. Where the loop stops first, for not_ours, the probe's
// lookup then finds the binding lost. Where the probe's lookup or the settle's before a rewind
// comes first, the loop then stops the run for the binding's loss while the run has not returned
// that lookup's reason (afterProbeLost). Where the listener's stop comes first, it has cancelled every
// run before its loop stops each (stopAll), and the probe's lookup made after that cancel finds
// not_ours; where the probe's lookup comes first, the listener's stop then cancels the run before
// it returns. Where the probe's lookup comes first and a registration of a new epoch then brings
// the session back, the new epoch's run starts a relay of its own rather than joining the one that
// lookup ended. In each row the relay ends once, its open receipt counted, with a relay_end record
// that names the cause recorded first.
func TestARunEndsForTheCauseThatDecidedItFirst(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		want  relayCancelReason
		naks  float64
		order func(t *testing.T, o *endOrder)
	}{
		{name: "the loop's stop before the probe's lookup", want: relayCancelNotOurs, order: func(t *testing.T, o *endOrder) {
			o.beginProbe(t)
			moveElsewhere(t, o.rig, o.sessionID)
			o.stopped(t)
			o.rig.relays.owned.Store(false)
			o.requireLookup(t, relayCancelTermEnded)
			o.probeGoes()
			o.requireAnswer(t, relayCancelNotOurs)
		}},
		{name: "the probe's lookup before the loop's stop", want: relayCancelNotOurs, order: func(t *testing.T, o *endOrder) {
			o.beginProbe(t)
			o.gate.holdLoop(t, o.rig.relays)
			moveElsewhere(t, o.rig, o.sessionID)
			o.probeGoes()
			o.requireAnswer(t, relayCancelNotOurs)
			o.rig.relays.setOwned(false)
			o.gate.release()
			o.stopped(t)
		}},
		{name: "the settle's lookup before the loop's stop", want: relayCancelNotOurs, naks: 1, order: func(t *testing.T, o *endOrder) {
			o.gate.holdLoop(t, o.rig.relays)
			o.standIn.reply(o.unanswered, bus.RelayReplyNak)
			nakUntil := o.rig.fake.Now().Add(o.rig.relays.nakDelay)
			o.rig.fake.AwaitArmedAt(t, "the settle's wait for the probe's nak delay", nakUntil)
			moveElsewhere(t, o.rig, o.sessionID)
			o.rig.fake.Set(nakUntil)
			o.requireAnswer(t, relayCancelNotOurs)
			o.rig.relays.setOwned(false)
			o.gate.release()
			o.stopped(t)
		}},
		{name: "the listener's stop before the probe's lookup", want: relayCancelListenerStopping, order: func(t *testing.T, o *endOrder) {
			o.beginProbe(t)
			o.gate.holdLoop(t, o.rig.relays)
			moveElsewhere(t, o.rig, o.sessionID)
			o.stopListener(t)
			o.requireLookup(t, relayCancelNotOurs)
			o.probeGoes()
			o.requireAnswer(t, relayCancelListenerStopping)
		}},
		{name: "the probe's lookup before the listener's stop", want: relayCancelNotOurs, order: func(t *testing.T, o *endOrder) {
			o.beginProbe(t)
			o.gate.holdLoop(t, o.rig.relays)
			moveElsewhere(t, o.rig, o.sessionID)
			o.probeGoes()
			o.requireAnswer(t, relayCancelNotOurs)
			o.stopListener(t)
		}},
		{name: "the probe's lookup before a new epoch's run", want: relayCancelNotOurs, order: func(t *testing.T, o *endOrder) {
			o.beginProbe(t)
			o.gate.holdLoop(t, o.rig.relays)
			moveElsewhere(t, o.rig, o.sessionID)
			o.probeGoes()
			o.requireAnswer(t, relayCancelNotOurs)
			o.rig.subscribe(t, consumerRegistration(o.sessionID, "epoch-2"))
			o.gate.release()
			if id := o.replaced(t); id == o.relayID {
				t.Fatalf("the new epoch's run joined relay %s, which the probe's lookup ended", id)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newOutcomeRig(t)
			log, lines := withRelayLog(t, rig)
			rig.relays.nakDelay = time.Second
			o := &endOrder{rig: rig, gate: newLoopGate(t, rig.relays), sessionID: "ses_outcome_end_decided",
				probing: make(chan struct{}, 1), lost: make(chan relayCancelReason, 1)}
			release := make(chan struct{})
			releaseOnce := sync.OnceFunc(func() { close(release) })
			t.Cleanup(releaseOnce)
			rig.relays.afterProbeLost = func(_ string, why relayCancelReason) {
				o.lost <- why
				<-release
			}
			probeGoes := make(chan struct{})
			o.probeGoes = sync.OnceFunc(func() { close(probeGoes) })
			t.Cleanup(o.probeGoes)
			rig.relays.beforeProbe = func(string) {
				o.probing <- struct{}{}
				<-probeGoes
			}
			rig.relays.setOwned(true)
			standIn, open := rig.openReceipt(t, o.sessionID)
			o.standIn = standIn
			before, _ := rig.relayOf(o.sessionID)
			o.relayID = before.id
			run := rig.runOf(t, open)
			o.run = run
			o.unanswered, o.backoff = rig.pauseOn(t, standIn, o.sessionID)

			row.order(t, o)
			releaseOnce()
			awaitEnded(t, run)
			o.gate.release()
			if o.stopping != nil {
				testwait.Receive(t, "the listener's stop to return", o.stopping)
			}
			requireRelayEnd(t, rig, o.sessionID, before.id, true)
			end := awaitRelayRecords(t, lines, relayEventEnd, map[string]any{"relay_id": before.id}, 1)[0]
			requireRecordIdentity(t, log, end)
			if end["cause"] != relayEndCause(row.want) || recordNumber(t, end, "open_receipts") != 1 {
				t.Fatalf("the relay end %v, want cause %s and the one open receipt", end, relayEndCause(row.want))
			}
			requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeNak): row.naks, outcomeSeries(outcomeReceived): 1})
		})
	}
}

// The edge answers nak again at each delay for a frame it withholds for want of a fresh
// repository answer (relaySocket.withhold): the relay counts the message refused once, under its
// first reason, and none of the marked naks as the session's nak.
func TestARepeatedRefusalOfOneMessageCountsOnce(t *testing.T) {
	t.Parallel()
	rig := newEdgeOutcomeRig(t)
	rig.relays.nakDelay = 20 * time.Millisecond
	rig.relays.setOwned(true)
	const sessionID = "ses_outcome_refused_again"
	socket := socketOver(t, rig.relayRig, sessionID, []string{"PRIV"})
	copies := forwardToSocket(t, rig.relayRig, sessionID, socket)
	subject := contracts.GithubRepositoryPrefix("acme", "pub") + ".pr.1"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", subject))
	rig.awaitStarted(t, sessionID)
	item := listenerTestEnvelope(subject, "outcome-github-"+id.New())
	item.Source = "github"
	item.Payload = `{"kind":"pr","action":"opened","repo":"acme/pub"}`
	if _, err := rig.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatalf("store a GitHub event: %v", err)
	}
	for range 3 {
		testwait.Receive(t, "a copy of the withheld GitHub event", copies)
	}
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeRefused): 1, refusalSeries(withheldAnswerUnknown): 1})
	requireCounts(t, rig.met, outcomeCounts{
		outcomeSeries(outcomeNak): 0, outcomeSeries(outcomeReceived): 0, outcomeSeries(outcomeDone): 0, handoverReceiptsMetric: 0,
	})
}

// The socket bridge's withheld answer names its reason in Envoy-Relay-Answer-Reason, the reason
// the relay counts its refusal under (relayAnswerOf). A reason the refusals' fixed list does not
// hold, as a replica of another release can write, counts refused once under other, and the
// refusals serve the series they served before it.
func TestAWithheldAnswerForAReasonOutsideTheListCountsAsOther(t *testing.T) {
	t.Parallel()
	rig, _, frame := sentFrameOver(t, newEdgeOutcomeRig(t))
	served := func() []string {
		var series []string
		for line := range strings.Lines(string(rig.met.Text(deliveryRefusalsMetric))) {
			if key, _, ok := strings.Cut(strings.TrimSpace(line), " "); ok && !strings.HasPrefix(key, "#") {
				series = append(series, key)
			}
		}
		return series
	}
	before := served()
	const unlisted = "reason_of_another_release"
	socket := socketOver(t, rig.relayRig, "ses_outcome_source", []string{"PRIV"})
	socket.withhold(frame.msg, frame.msg.Header.Get(bus.RelayHeaderSubject), frameDrops(unlisted), nil)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeRefused): 1, refusalSeries(metrics.Other): 1})
	requireCounts(t, rig.met, outcomeCounts{
		outcomeSeries(outcomeReceived): 0, outcomeSeries(outcomeDone): 0, outcomeSeries(outcomeNak): 0, handoverReceiptsMetric: 0,
	})
	if after := served(); !slices.Equal(after, before) {
		t.Fatalf("after a refusal under %q the relay serves %v, want the series it served before, %v", unlisted, after, before)
	}
}

func socketOver(t *testing.T, rig *relayRig, sessionID string, projects []string) *relaySocket {
	t.Helper()
	logger := rig.harness.config.logger
	return &relaySocket{sockets: &relaySockets{client: rig.harness.client, logger: logger}, session: sessionID,
		admitted: ciphertoken.Caller{Projects: projects},
		repositories: newEdgeRepositories("http://broker.example", listenerBrokerAccount(edgeAccountToken), projects,
			newEdgeWithheldCounter(metrics.New()), logger)}
}

func forwardToSocket(t *testing.T, rig *relayRig, sessionID string, socket *relaySocket) <-chan *natsgo.Msg {
	t.Helper()
	copies := make(chan *natsgo.Msg, 64)
	conn := testnats.Connect(t, rig.url)
	if _, err := conn.Subscribe(bus.DeliverSubject(sessionID), func(msg *natsgo.Msg) {
		socket.forward(1, msg)
		select {
		case copies <- msg:
		default:
		}
	}); err != nil {
		t.Fatalf("subscribe %s's relay subject: %v", sessionID, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	return copies
}

// A restart at the floor drops the done ranges at or below the floor it read and keeps those above
// it: a message completed out of order, above one the session left unanswered, stays done, and its
// copy after the restart counts no second receipt or completion. The restart is a paused run's
// rewind, which the session's registration of a new topic makes with no reply to the probe
// (followDuringPause), so the unanswered message's first receipt comes after it.
func TestACompletedOutOfOrderIdentitySurvivesAConsumerRestart(t *testing.T) {
	t.Parallel()
	rig := startOutcomeRig(t)
	const sessionID = "ses_outcome_out_of_order"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	rig.register(t, sessionID)
	rig.awaitStarted(t, sessionID)
	inOrder, inOrderSeq := storeAs(t, rig.relayRig, sessionID, "done-")
	requireFrames(t, standIn.receive(t, 1), inOrder)
	awaitAcked(t, rig.consumers, sessionID, inOrderSeq)
	standIn.silent.Store(true)
	unanswered, unansweredSeq := storeAs(t, rig.relayRig, sessionID, "silent-")
	requireFrames(t, standIn.receive(t, 1), unanswered)
	standIn.silent.Store(false)
	outOfOrder, outOfOrderSeq := storeAs(t, rig.relayRig, sessionID, "done-")
	requireFrames(t, standIn.receive(t, 1), outOfOrder)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 2})
	awaitAckState(t, rig.consumers, sessionID, 1, inOrderSeq)
	if view, _ := rig.relayOf(sessionID); !slices.Equal(view.done, []seqRange{{inOrderSeq, inOrderSeq}, {outOfOrderSeq, outOfOrderSeq}}) {
		t.Fatalf("before the restart the relay holds done %v, want %d and %d", view.done, inOrderSeq, outOfOrderSeq)
	}

	standIn.silent.Store(true)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	expireReceiptWait(t, rig.fake)
	deadline := rig.fake.Now().Add(relayPauseFirst)
	rig.fake.AwaitArmedAt(t, "the relay's pause backoff in waitPause", deadline)
	standIn.silent.Store(false)
	leavePullWaiting(t, rig.harness.client.Conn, sessionID)
	rig.followDuringPause(t, sessionID, pauseFollowedTopic)
	again := standIn.receive(t, 1)
	requireFrames(t, again, unanswered)
	standIn.reply(again[0], bus.RelayReplyReceived)
	requireFrames(t, standIn.receive(t, 1), outOfOrder)
	view := rig.awaitRelay(t, sessionID, "drop the done ranges at or below the restart's floor", func(view relayView) bool {
		return slices.Equal(view.done, []seqRange{{outOfOrderSeq, outOfOrderSeq}})
	})
	if !slices.Equal(view.identities, []uint64{unansweredSeq}) {
		t.Fatalf("after the restart the relay holds unsettled messages %v, want %d alone", view.identities, unansweredSeq)
	}
	standIn.reply(again[0], bus.RelayReplyDone)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 3})
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeRedelivered): 2})
	requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 2, handoverReceiptsMetric: 1})
	requireRewinds(t, rig.relayRig, sessionID, relayRewindWakeFilterChanged.String())
}

// A message the relay framed and did not see completed, at or below the floor a later start read,
// stays in the relay's record: only the relay acknowledges a session consumer, so the stream
// removed it, and the presence observer settles it. A purge moves the consumer's floor past it.
func TestAnUnfinishedIdentityBelowTheFloorWaitsForThePresenceObserver(t *testing.T) {
	t.Parallel()
	rig := startOutcomeRig(t)
	const sessionID = "ses_outcome_below_floor"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	rig.register(t, sessionID)
	rig.awaitStarted(t, sessionID)
	unanswered, deadline := rig.pauseOn(t, standIn, sessionID)
	if err := rig.harness.client.JS().PurgeStream(bus.Stream, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("purge the stream: %v", err)
	}
	rig.fake.Set(deadline)
	testwait.Until(t, "the restart after the purge to read a floor at or above the unanswered message", func() (uint64, bool) {
		info, err := rig.consumers.Info(testwait.Context(t), sessionID)
		if err != nil {
			return 0, false
		}
		return info.AckFloor.Stream, info.AckFloor.Stream >= unanswered.seq && info.NumAckPending == 0
	})
	marker, _ := storeAs(t, rig.relayRig, sessionID, "done-")
	standIn.silent.Store(false)
	requireFrames(t, standIn.receive(t, 1), marker)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 1})
	if view, _ := rig.relayOf(sessionID); !slices.Equal(view.identities, []uint64{unanswered.seq}) {
		t.Fatalf("after a start at a floor past it the relay holds unsettled messages %v, want %d", view.identities, unanswered.seq)
	}
}

func consumerInfoReads(t *testing.T, rig *outcomeRig, sessionID string) func() int {
	t.Helper()
	return requestsOn(t, rig, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+fixedConsumerName(t, sessionID))
}

func requestsOn(t *testing.T, rig *outcomeRig, subject string) func() int {
	t.Helper()
	watcher := testnats.Connect(t, rig.url)
	reads, err := watcher.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("watch the requests on %s: %v", subject, err)
	}
	marker := natsgo.NewInbox()
	markers, err := watcher.SubscribeSync(marker)
	if err != nil {
		t.Fatalf("subscribe the count's marker: %v", err)
	}
	if err := watcher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the watcher's subscriptions: %v", err)
	}
	return func() int {
		t.Helper()
		if err := rig.deps.consumers.consumers.Publish(testwait.Context(t), &natsgo.Msg{Subject: marker}); err != nil {
			t.Fatalf("send the count's marker on the session-consumer connection: %v", err)
		}
		if _, err := markers.NextMsgWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("the count's marker at the watcher: %v", err)
		}
		counted, _, err := reads.Pending()
		if err != nil {
			t.Fatalf("count the requests on %s: %v", subject, err)
		}
		return counted
	}
}

// Two sessions' messages interleave on one stream, so the relay of ses_floor_odd sees its session
// complete every other sequence, and its record holds a done range for each completion, none
// adjacent to another. Within one pass of one run, with no restart and no recreation of its
// consumer, a full registration of the same epoch reads the consumer's floor: the outcome rig opens
// no known-session store, so every registration takes the full path. The next message stored for
// the session, the first the consumer delivers after that read, lets the record drop every done
// range at or below the floor: it then holds that message's completion alone, and still the
// message the session received and did not complete, its receipt open. A watcher of the
// consumer's info subject counts the registration's consumer call and its confirm's repair
// (sessionDelivery.consumerFor, confirmRegistered), each one Ensure, and nothing else from the
// session-consumer connection over the whole window, the relay's pass included.
func TestAnInterleavedSessionsDoneRangesShrinkWithinOnePassAtAFullRegistrationsFloor(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	rig := newOutcomeRigOnAStillBus(t, url, url)
	rig.relays.setOwned(true)
	const odd, even, completions = "ses_floor_odd", "ses_floor_even", 8
	oddIn := startSessionStandIn(t, rig.url, odd, answerByPrefix)
	evenIn := startSessionStandIn(t, rig.url, even, answerByPrefix)
	rig.register(t, odd)
	rig.register(t, even)
	rig.awaitStarted(t, odd)
	rig.awaitStarted(t, even)

	var oddItems, evenItems []contracts.Envelope
	var oddDone []seqRange
	for range completions {
		item, seq := storeAs(t, rig.relayRig, odd, "done-")
		oddItems, oddDone = append(oddItems, item), append(oddDone, seqRange{seq, seq})
		item, _ = storeAs(t, rig.relayRig, even, "done-")
		evenItems = append(evenItems, item)
	}
	open, openSeq := storeAs(t, rig.relayRig, odd, "open-")
	requireFrames(t, oddIn.receive(t, completions+1), append(oddItems, open)...)
	requireFrames(t, evenIn.receive(t, completions), evenItems...)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 2 * completions, outcomeSeries(outcomeReceived): 2*completions + 1})
	lastDone := oddDone[completions-1].last
	awaitAckState(t, rig.consumers, odd, 1, lastDone)
	if view, _ := rig.relayOf(odd); !slices.Equal(view.done, oddDone) || !slices.Equal(view.identities, []uint64{openSeq}) {
		t.Fatalf("before the registration the relay of %s holds done ranges %v and unsettled messages %v, want %v and %d", odd, view.done, view.identities, oddDone, openSeq)
	}
	run := rig.ownerOf(t, odd)
	restartedAt := run.restartedAt.Load()
	consumer, err := rig.consumers.Info(testwait.Context(t), odd)
	if err != nil {
		t.Fatalf("read %s's consumer: %v", odd, err)
	}
	if consumer.AckFloor.Stream < lastDone || consumer.AckFloor.Stream >= openSeq || consumer.Delivered.Stream != openSeq {
		t.Fatalf("%s's consumer reports an ack floor of %d and a delivery up to %d, want a floor from %d below %d and delivery up to %d",
			odd, consumer.AckFloor.Stream, consumer.Delivered.Stream, lastDone, openSeq, openSeq)
	}
	infoReads := consumerInfoReads(t, rig, odd)

	rig.register(t, odd)
	floor := rig.awaitRelay(t, odd, "take the registration's floor of its consumer", func(view relayView) bool { return !view.pending.created.IsZero() }).pending
	if want := (relayConsumerFloor{streamID: rig.streamID(t), created: consumer.Created, ackFloor: consumer.AckFloor.Stream, delivered: openSeq}); floor.streamID != want.streamID ||
		!floor.created.Equal(want.created) || floor.ackFloor != want.ackFloor || floor.delivered != want.delivered {
		t.Fatalf("the registration's floor of %s's consumer is %+v, want %+v", odd, floor, want)
	}
	between, _ := storeAs(t, rig.relayRig, even, "done-")
	late, lateSeq := storeAs(t, rig.relayRig, odd, "done-")
	requireFrames(t, evenIn.receive(t, 1), between)
	requireFrames(t, oddIn.receive(t, 1), late)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 2*completions + 2})
	view, _ := rig.relayOf(odd)
	if !slices.Equal(view.done, []seqRange{{lateSeq, lateSeq}}) {
		t.Fatalf("after the frame past the registration's floor the relay of %s holds done ranges %v, want %d alone: the completions at or below the floor %d are retained",
			odd, view.done, lateSeq, floor.ackFloor)
	}
	if !slices.Equal(view.identities, []uint64{openSeq}) || view.open != 1 || !view.pending.created.IsZero() {
		t.Fatalf("after the frame past the registration's floor the relay of %s holds unsettled messages %v, %d open receipts and a floor %+v pending; want %d, 1 and none",
			odd, view.identities, view.open, view.pending, openSeq)
	}
	if reads := infoReads(); reads != 2 {
		t.Fatalf("the registration and the pass after it read %s's consumer %d times, want 2: the registration's consumer call and its confirm's repair", odd, reads)
	}
	if owner := rig.ownerOf(t, odd); owner != run || run.restartedAt.Load() != restartedAt {
		t.Fatalf("the relay of %s is held by run %s, last started at mark %d; want run %s from mark %d: no new run and no restart", odd, owner.id, run.restartedAt.Load(), run.id, restartedAt)
	}
	if after, err := rig.consumers.Info(testwait.Context(t), odd); err != nil || !after.Created.Equal(consumer.Created) {
		t.Fatalf("%s's consumer after the window: %+v, %v; want the one created at %s", odd, after, err, consumer.Created)
	}
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): 2*completions + 3})
	requireCounts(t, rig.met, outcomeCounts{
		outcomeSeries(outcomeReceived): 2*completions + 3, outcomeSeries(outcomeDone): 2*completions + 2, handoverReceiptsMetric: 0,
		openReceiptsMetric: 1, outcomeSeries(outcomeRedelivered): 0,
	})
}

// A session whose messages fall between messages of a subject no session follows holds a done
// range for each completion, and with no registration after its first, nothing offers its relay's
// record a floor but the relay's own read of its consumer (floorReadDueLocked). The relay's bound
// and interval are set low, and a watcher of the consumer's info subject counts its reads.
//
// First each round completes half a bound of messages at one reading of the relays' clock, waits
// for a read the round started to finish, and steps the clock an interval. Over those rounds the
// session completes six times the bound; after each round the record holds no more done ranges
// than the bound and one round's completions, and the consumer was read at most once in the round.
//
// Then the rounds go on with the clock held, until the session has completed four times the bound
// in that one interval: the record passes the bound, the floor the read offers is applied, and the
// record passes the bound again. The consumer is read exactly once in the interval, and the record
// ends it past the bound with no floor pending, so only the interval held back a second read. One
// interval later the next round reads the consumer again, and the round after it holds no more
// than the bound and one round's completions. The relay keeps its run and makes no restart.
func TestARelayWhoseCompletionsInterleaveKeepsItsDoneRangesWithinTheBound(t *testing.T) {
	t.Parallel()
	const (
		sessionID     = "ses_floor_bound"
		bound         = 8
		perRound      = bound / 2
		steppedRounds = 12
		heldRounds    = 8
		interval      = time.Minute
	)
	url := testnats.URL(t)
	rig := newOutcomeRigOnAStillBus(t, url, url)
	rig.relays.doneRangesBound, rig.relays.floorReadInterval = bound, interval
	rig.relays.setOwned(true)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	rig.register(t, sessionID)
	rig.awaitStarted(t, sessionID)
	run := rig.ownerOf(t, sessionID)
	restartedAt := run.restartedAt.Load()
	infoReads := consumerInfoReads(t, rig, sessionID)
	unfollowed := contracts.LegacyAgentSubject("ses_floor_bound_unfollowed")

	completed, counted := 0, 0
	round := func() (relayView, int) {
		t.Helper()
		items := make([]contracts.Envelope, 0, perRound)
		for range perRound {
			item, _ := storeAs(t, rig.relayRig, sessionID, "done-")
			items = append(items, item)
			rig.storeEvent(t, unfollowed)
		}
		requireFrames(t, standIn.receive(t, perRound), items...)
		completed += perRound
		awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): float64(completed)})
		view := rig.awaitRelay(t, sessionID, "end any read of its consumer", func(view relayView) bool { return !view.reading })
		total := infoReads()
		reads := total - counted
		counted = total
		return view, reads
	}
	withinOneRound := func(view relayView) {
		t.Helper()
		if len(view.done) > bound+perRound {
			t.Fatalf("after %d completions the relay of %s holds %d done ranges, more than the bound %d and one round's %d completions: %v",
				completed, sessionID, len(view.done), bound, perRound, view.done)
		}
	}

	for range steppedRounds {
		view, reads := round()
		withinOneRound(view)
		if reads > 1 {
			t.Fatalf("after %d completions, at one reading of the relays' clock, %s's consumer was read %d times in the round, want at most 1", completed, sessionID, reads)
		}
		rig.fake.Advance(interval)
	}
	if counted == 0 {
		t.Fatalf("over %d completions, %d times the bound, the relay of %s never read its consumer", completed, completed/bound, sessionID)
	}

	heldFrom, heldReads := completed, 0
	var view relayView
	for range heldRounds {
		var reads int
		view, reads = round()
		heldReads += reads
		if len(view.done) > bound+perRound+completed-heldFrom {
			t.Fatalf("after %d completions, %d of them in one interval, the relay of %s holds %d done ranges, more than the bound %d, one round's %d completions before the interval and the interval's: %v",
				completed, completed-heldFrom, sessionID, len(view.done), bound, perRound, view.done)
		}
	}
	if heldReads != 1 || len(view.done) <= bound || !view.pending.created.IsZero() {
		t.Fatalf("over %d completions in one interval the relay of %s read its consumer %d times and ends it holding %d done ranges and the floor %+v pending; want 1 read, its floor applied and the ranges past the bound %d again",
			completed-heldFrom, sessionID, heldReads, len(view.done), view.pending, bound)
	}
	rig.fake.Advance(interval)
	if _, reads := round(); reads != 1 {
		t.Fatalf("one interval later, past the bound, the relay of %s read its consumer %d times in the round, want 1", sessionID, reads)
	}
	view, _ = round()
	withinOneRound(view)
	if owner := rig.ownerOf(t, sessionID); owner != run || run.restartedAt.Load() != restartedAt {
		t.Fatalf("the relay of %s is held by run %s, last started at mark %d; want run %s from mark %d: no new run and no restart", sessionID, owner.id, run.restartedAt.Load(), run.id, restartedAt)
	}
}

// Adjacent messages that one sweep removes leave one done range and an entry each, for the copies
// the relay's run may still have pulled. A bound's worth of them passes the bound only with the
// last, and that sweep still starts the relay's read of its consumer.
func TestASweepOfABoundsWorthOfAdjacentMessagesReadsTheConsumer(t *testing.T) {
	t.Parallel()
	const sessionID, bound = "ses_floor_removed", 8
	rig := newOutcomeRig(t)
	rig.relays.doneRangesBound, rig.relays.floorReadInterval = bound, time.Minute
	rig.relays.setOwned(true)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	rig.register(t, sessionID)
	rig.awaitStarted(t, sessionID)
	infoReads := consumerInfoReads(t, rig, sessionID)
	var last uint64
	for range bound {
		_, last = storeAs(t, rig.relayRig, sessionID, "open-")
		standIn.receive(t, 1)
	}
	rig.awaitRelay(t, sessionID, "hold every message's open receipt", func(view relayView) bool { return view.open == bound })
	before := infoReads()
	streamID, err := rig.harness.client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	rig.relays.presenceSweep(streamID, last+1, rig.relays.presenceReadStarts())
	view := rig.awaitRelay(t, sessionID, "end any read of its consumer", func(view relayView) bool { return !view.reading })
	if len(view.identities) != 0 || len(view.done) != 1 {
		t.Fatalf("the plant did not take: after the sweep the relay holds %+v, want no message and one done range", view)
	}
	if reads := infoReads() - before; reads != 1 {
		t.Errorf("the sweep of %d adjacent messages, the bound, started %d reads of the consumer, want 1", bound, reads)
	}
}

// A message a done marked withheld settles keeps its record until the floor passes it, and adjacent
// settled sequences join one done range, so the relay's read of its consumer counts the records it
// keeps beside its done ranges. The bound is set low, and the session answers each of a bound's
// worth of adjacent messages done, marked withheld by its answer alone, as an edge socket that holds
// the message's project does. Only the last passes the bound, beside the one done range: the relay
// then starts a read of its consumer, and the next message's frame applies the floor that read
// offers, which drops each kept record at or below it.
// Control: a read that counts the done ranges alone starts none.
func TestRecordsKeptAfterWithheldDonesStartAFloorReadPastTheBound(t *testing.T) {
	t.Parallel()
	const sessionID, bound = "ses_floor_kept_withheld", 2
	rig := newEdgeOutcomeRig(t)
	rig.relays.doneRangesBound, rig.relays.floorReadInterval = bound, time.Minute
	rig.relays.setOwned(true)
	standIn := startSessionStandIn(t, rig.url, sessionID, func(relayedFrame) []string { return nil })
	rig.register(t, sessionID)
	rig.awaitStarted(t, sessionID)
	for range bound {
		item, seq := storeAs(t, rig.relayRig, sessionID, "held-")
		frame := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{frame}, item)
		withheld := &natsgo.Msg{Subject: frame.msg.Reply, Header: natsgo.Header{}, Data: []byte(bus.RelayReplyDone)}
		withheld.Header.Set(relayHeaderAnswer, relayAnswerWithheld)
		withheld.Header.Set(relayHeaderAnswerReason, withheldProjectNotHeld)
		if err := standIn.conn.PublishMsg(withheld); err != nil {
			t.Fatalf("answer the frame done, marked withheld: %v", err)
		}
		awaitAcked(t, rig.consumers, sessionID, seq)
	}
	awaitCounts(t, rig.met, outcomeCounts{refusedOutcome: bound})
	view, _ := rig.relayOf(sessionID)
	if len(view.done) != 1 {
		t.Fatalf("UNKNOWN: the relay of %s holds done ranges %v, want the %d adjacent settled sequences in one", sessionID, view.done, bound)
	}
	if !view.reading && view.pending.created.IsZero() {
		t.Fatalf("after %d adjacent withheld dones the relay of %s keeps the records %v in one done range and neither reads its consumer nor holds a floor from a read; want a read begun past the bound %d",
			bound, sessionID, view.kept, bound)
	}
	floor := rig.awaitRelay(t, sessionID, "end its read of its consumer", func(view relayView) bool { return !view.reading }).pending.ackFloor
	if floor == 0 {
		t.Fatalf("UNKNOWN: the read of %s's consumer offered the ack floor 0, below every withheld done", sessionID)
	}
	item, _ := storeAs(t, rig.relayRig, sessionID, "held-")
	requireFrames(t, standIn.receive(t, 1), item)
	view, _ = rig.relayOf(sessionID)
	if len(view.kept) > 0 && view.kept[0] <= floor {
		t.Fatalf("once the next frame applied the ack floor %d its read offered, the relay of %s keeps the records %v, want none at or below the floor", floor, sessionID, view.kept)
	}
}

func holdFloorReads(relays *sessionRelays, record *relayRecord) (release func()) {
	setReadAt := func(at time.Time) {
		relays.framesMu.Lock()
		defer relays.framesMu.Unlock()
		record.floorReadAt = at
	}
	setReadAt(relays.clk().Now().Add(relays.floorReadInterval))
	return func() { setReadAt(time.Time{}) }
}

func TestTheAnsweredRangesBetweenRemovedMessagesAreHeldToTheBound(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_floor_removed"
		bound     = 2
		rounds    = 5
	)
	url := testnats.URL(t)
	rig := newOutcomeRigOnAStillBus(t, url, url)
	rig.relays.doneRangesBound = bound
	rig.relays.setOwned(true)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	rig.register(t, sessionID)
	rig.awaitStarted(t, sessionID)
	streamID, err := rig.harness.client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	holdFloorReads(rig.relays, rig.ownerOf(t, sessionID).relay)
	var kept seqRanges
	for round := range rounds {
		item, sequence := storeAs(t, rig.relayRig, sessionID, "done-")
		gone, removed := storeAs(t, rig.relayRig, sessionID, "open-")
		if round < bound {
			kept = append(kept, seqRange{sequence, sequence})
		}
		requireFrames(t, standIn.receive(t, 2), item, gone)
		awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): float64(round + 1), outcomeSeries(outcomeReceived): float64(2 * (round + 1))})
		rig.awaitRelay(t, sessionID, "count the send of the message to delete", func(view relayView) bool {
			return slices.Equal(view.identities, []uint64{removed}) && view.sends == 1
		})
		if err := rig.harness.client.JS().DeleteMsg(bus.Stream, removed, natsgo.Context(testwait.Context(t))); err != nil {
			t.Fatalf("delete message %d: %v", removed, err)
		}
		rig.relays.presenceRemoved(streamID, removed)
		run := rig.ownerOf(t, sessionID)
		rig.relays.framesMu.Lock()
		done := run.relay.done[streamID]
		settled, answered := slices.Clone(done.all), slices.Clone(done.answered)
		rig.relays.framesMu.Unlock()
		if len(settled) > 1 {
			t.Fatalf("UNKNOWN: after round %d the settled ranges are %v, want one", round+1, settled)
		}
		if !slices.Equal(answered, kept) {
			t.Fatalf("after round %d the relay holds the answered ranges %v, want %v: the first %d and no later one", round+1, answered, kept, bound)
		}
	}
}

func TestTheRangesThatNoFrameSettlesAreHeldToTheBound(t *testing.T) {
	t.Parallel()
	const bound, rounds = 2, 4
	for _, row := range []struct {
		name, sessionID string
		settle          func(relays *sessionRelays, run *relayRun, streamID string, msg bus.SessionMessage) error
		leavesBetween   bool
		ranges          func(done *settledRanges) seqRanges
	}{
		{"answered from memory", "ses_floor_repeated", func(relays *sessionRelays, run *relayRun, streamID string, msg bus.SessionMessage) error {
			relays.repeatAnswered(run.sessionID, session.ExpiryKey{StreamID: streamID, Sequence: msg.StreamSeq})
			return msg.Ack()
		}, false, func(done *settledRanges) seqRanges { return done.answered }},
		{"withheld between messages that left the stream", "ses_floor_withheld", func(relays *sessionRelays, run *relayRun, streamID string, msg bus.SessionMessage) error {
			held := relays.messageHeld(run, streamID, msg.StreamSeq)
			relays.refuse(run, streamID, msg, "", withheldProjectNotHeld, relays.acknowledgeWithheld(run.sessionID, streamID, msg, frameDrops(withheldProjectNotHeld)), held)
			return nil
		}, true, func(done *settledRanges) seqRanges { return done.withheld }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			rig := newOutcomeRigOnAStillBus(t, url, url)
			rig.relays.doneRangesBound = bound
			rig.register(t, row.sessionID)
			run := &relayRun{sessionID: row.sessionID, done: make(chan struct{}), resume: make(chan uint64, 1)}
			rig.relays.relayFor(row.sessionID, nil, run, relayStartRegistration)
			start, pull, _ := rig.relays.restart(testwait.Context(t), run)
			if pull == nil {
				t.Fatal("the relay pulls no messages")
			}
			defer pull.Stop()
			holdFloorReads(rig.relays, run.relay)
			take := func(round int) bus.SessionMessage {
				_, sequence := storeAs(t, rig.relayRig, row.sessionID, "open-")
				msg, err := pull.Next(testwait.Context(t))
				if err != nil || msg.StreamSeq != sequence {
					t.Fatalf("round %d pulled message %d: %v, want %d", round, msg.StreamSeq, err, sequence)
				}
				return msg
			}
			var kept seqRanges
			for round := range rounds {
				var settled seqRange
				for range 2 {
					msg := take(round + 1)
					if err := row.settle(rig.relays, run, start.StreamID, msg); err != nil {
						t.Fatalf("acknowledge message %d: %v", msg.StreamSeq, err)
					}
					settled = seqRange{msg.StreamSeq - 1, msg.StreamSeq}
				}
				if round < bound {
					kept = append(kept, settled)
				}
				if row.leavesBetween {
					msg := take(round + 1)
					rig.relays.framesMu.Lock()
					rig.relays.settleLocked(run.relay, rig.relays.identityLocked(run.relay, relayIdentityKey{streamID: start.StreamID, seq: msg.StreamSeq}))
					rig.relays.framesMu.Unlock()
					if err := msg.Ack(); err != nil {
						t.Fatalf("acknowledge message %d: %v", msg.StreamSeq, err)
					}
				} else {
					rig.storeEvent(t, contracts.LegacyAgentSubject("ses_floor_unfollowed"))
				}
				rig.relays.framesMu.Lock()
				ranges := slices.Clone(row.ranges(run.relay.settledOn(start.StreamID)))
				rig.relays.framesMu.Unlock()
				if !slices.Equal(ranges, kept) {
					t.Fatalf("after round %d the relay holds the ranges %v, want %v: the first %d whole and no later one", round+1, ranges, kept, bound)
				}
			}
		})
	}
}

// A read the relay makes of its own consumer (readFloor) that the server answers only once the
// consumer was made again, on a stream made again, offers nothing. The read began for the done
// ranges of the old stream, and the consumer it finds is the one the relay's latest start left
// standing, so floorOffered's own check would take its floor under the old stream's name in place
// of the floor a full registration offered on the new stream (the outcome rig opens no
// known-session store, so every registration takes the full path). A relay between the
// session-consumer connection and the server holds the read's request while the stream is made
// again, a registration at a new epoch makes the consumer again and restarts the relay on it, and
// a second registration offers its floor. Once the held read is answered, the registration's floor
// is still the one pending, and the next message of the new stream prunes the record to it.
func TestAFloorReadAnsweredForAConsumerMadeSinceItBeganOffersNothing(t *testing.T) {
	t.Parallel()
	const sessionID, bound = "ses_floor_read_generation", 2
	name, _ := bus.SessionConsumerName(sessionID)
	url := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+name)
	rig := newOutcomeRigOnAStillBus(t, url, relay.URL())
	rig.relays.doneRangesBound, rig.relays.floorReadInterval = bound, time.Minute
	rig.relays.setOwned(true)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	rig.register(t, sessionID)
	started := rig.awaitStarted(t, sessionID)
	unfollowed := contracts.LegacyAgentSubject("ses_floor_read_generation_unfollowed")
	completed := 0
	complete := func(n int) []uint64 {
		t.Helper()
		items, seqs := make([]contracts.Envelope, 0, n), make([]uint64, 0, n)
		for range n {
			item, seq := storeAs(t, rig.relayRig, sessionID, "done-")
			items, seqs = append(items, item), append(seqs, seq)
			rig.storeEvent(t, unfollowed)
		}
		requireFrames(t, standIn.receive(t, n), items...)
		completed += n
		awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): float64(completed)})
		return seqs
	}

	release := make(chan struct{})
	var releasing sync.Once
	answer := func() { releasing.Do(func() { close(release) }) }
	t.Cleanup(answer)
	relay.HoldNext(release)
	complete(bound + 1)
	rig.awaitRelay(t, sessionID, "start a read of its consumer", func(view relayView) bool { return view.reading })
	testwait.Until(t, "the read of "+sessionID+"'s consumer to be held at the relay", func() (int, bool) {
		sent := relay.Sent()
		return sent, sent == 1
	})

	recreateStream(t, rig.harness.client, false)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	restarted := rig.awaitRelay(t, sessionID, "start on the consumer made again", func(view relayView) bool {
		return view.started && !view.generation.Equal(started.generation)
	})
	if !restarted.reading {
		t.Fatalf("the relay of %s no longer holds its read of the consumer created at %s", sessionID, started.generation)
	}
	newStream, err := rig.harness.client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the identity of the stream made again: %v", err)
	}
	seqs := complete(2)
	awaitAckState(t, rig.consumers, sessionID, 0, seqs[1])
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	offered := rig.awaitRelay(t, sessionID, "take the registration's floor of the consumer made again", func(view relayView) bool {
		return !view.pending.created.IsZero()
	}).pending
	if offered.streamID != newStream || !offered.created.Equal(restarted.generation) {
		t.Fatalf("the registration's floor of %s's consumer is %+v, want one of stream %s and the consumer created at %s", sessionID, offered, newStream, restarted.generation)
	}

	answer()
	view := rig.awaitRelay(t, sessionID, "end its read of its consumer", func(view relayView) bool { return !view.reading })
	if view.pending.streamID != offered.streamID || !view.pending.created.Equal(offered.created) ||
		view.pending.ackFloor != offered.ackFloor || view.pending.delivered != offered.delivered {
		t.Fatalf("once the read begun on the consumer created at %s was answered, the relay of %s holds the floor %+v pending, want the registration's %+v on the stream made again",
			started.generation, sessionID, view.pending, offered)
	}
	last := complete(1)[0]
	if view, _ := rig.relayOf(sessionID); !slices.Equal(view.done, []seqRange{{last, last}}) {
		t.Fatalf("after the message past the registration's floor the relay of %s holds done ranges %v, want %d alone", sessionID, view.done, last)
	}
}

type floorRig struct {
	relays *sessionRelays
	met    *metrics.Registry
	run    *relayRun
}

const floorStream = "stream-floor"

func newFloorRig(created time.Time) *floorRig {
	met := metrics.New()
	outcomes := newDeliveryOutcomes(met)
	relays := &sessionRelays{delivery: &sessionDelivery{outcomes: outcomes}, clock: clocktest.New(presenceStart)}
	outcomes.follow(relays)
	run := &relayRun{sessionID: "ses_floor"}
	relays.relayFor(run.sessionID, nil, run, relayStartRegistration)
	relays.looks.relays = func(string) (bool, relayCancelReason, uint64) { return true, relayCancelUnknown, 0 }
	relays.looks.restarted = func(string) {}
	rig := &floorRig{relays: relays, met: met, run: run}
	relays.looks.look(run.sessionID, consumerLook{by: lookRestart, relay: run.relay.looks, start: bus.SessionConsumerStart{CreatedAt: created}})
	rig.start(created)
	return rig
}

func (m *sessionRelays) relayStarted(run *relayRun, start bus.SessionConsumerStart) bus.SessionConsumerStart {
	started, publish := m.recordRelayStart(run, start)
	publish()
	return started
}

func makes(m *sessionRelays, run *relayRun, start bus.SessionConsumerStart) bus.SessionConsumerStart {
	createsOwn(m, run, start)
	return m.relayStarted(run, start)
}

func createsOwn(m *sessionRelays, run *relayRun, start bus.SessionConsumerStart) {
	create := &bus.SentCreate{Plan: start}
	create.Sends()
	create.Answers(&jetstream.ConsumerInfo{Created: start.CreatedAt}, nil)
	m.looks.look(run.sessionID, consumerLook{by: lookRestart, relay: run.relay.looks, runID: run.id, start: start,
		steps: []bus.SessionConsumerStep{{Kind: bus.ConsumerCreateSent, Create: create}}})
}

func (r *floorRig) start(created time.Time) {
	r.relays.relayStarted(r.run, bus.SessionConsumerStart{StreamID: floorStream, CreatedAt: created})
}

func (r *floorRig) frame(streamID string, seq uint64) *relayFrame {
	frame := &relayFrame{run: r.run, streamID: streamID, streamSeq: seq, relay: r.run.relay, whole: &relayToken{}}
	r.relays.framesMu.Lock()
	r.relays.frameRecordedLocked(frame, bus.SessionMessage{Subject: "notifications.agent.ses_floor", StreamSeq: seq, Delivered: 1, StoredAt: presenceStoredAt(seq)})
	r.relays.framesMu.Unlock()
	r.relays.framePublished(frame, true)
	return frame
}

func (r *floorRig) reply(frame *relayFrame, replies ...string) {
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	for _, reply := range replies {
		r.relays.replyCountedLocked(frame.whole, frame.relay, frame.identity, reply, true, false, false, "")
	}
}

func (r *floorRig) complete(streamID string, seqs ...uint64) {
	for _, seq := range seqs {
		r.reply(r.frame(streamID, seq), bus.RelayReplyReceived, bus.RelayReplyDone)
	}
}

func (r *floorRig) offer(floor relayConsumerFloor) { r.relays.floorOffered(r.run, floor) }

func (r *floorRig) done(streamID string) []seqRange {
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	if done := r.run.relay.done[streamID]; done != nil {
		return slices.Clone(done.all)
	}
	return nil
}

func (r *floorRig) view() relayView {
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	return viewOf(r.run.relay)
}

func (r *floorRig) requireDone(t *testing.T, what, streamID string, want ...seqRange) {
	t.Helper()
	if done := r.done(streamID); !slices.Equal(done, want) {
		t.Fatalf("%s the record holds done ranges %v of %s, want %v", what, done, streamID, want)
	}
}

// Each stream has its own boundary and prior delivery position, even while receipts of the
// old stream's forgotten frames remain outstanding. A kept start on the new stream leaves
// that stream's first boundary, and a recreation raises it only within the same stream.
func TestReceiptPositionsBelongToTheirStreamAcrossRecreation(t *testing.T) {
	t.Parallel()
	created := presenceStart.Add(-time.Hour)
	rig := newFloorRig(created)
	makes(rig.relays, rig.run, bus.SessionConsumerStart{
		StreamID: floorStream, LastSeq: 100, PriorDelivered: 90, CreatedAt: created,
	})
	old := rig.frame(floorStream, 80)
	acker := &countingAcker{}
	old.acker, old.whole.name = acker, "old"
	rig.run.outstanding = map[string]*relayFrame{"old": old}
	dropped := rig.relays.forget(rig.run, relayForgetPause)
	if dropped["old"] != old || old.acker != acker || old.run != rig.run {
		t.Fatal("forget changed the frames release still needs to return to the server")
	}
	const nextStream = "stream-recreated"
	makes(rig.relays, rig.run, bus.SessionConsumerStart{
		StreamID: nextStream, LastSeq: 2, CreatedAt: created.Add(time.Hour),
	})
	rig.complete(nextStream, 3)
	requireCounts(t, rig.met, outcomeCounts{
		outcomeSeries(outcomeReceived): 1, handoverReceiptsMetric: 0,
		outcomeSeries(outcomeSent): 2, outcomeSeries(outcomeRedelivered): 1, outcomeSeries(outcomeDone): 1,
	})
	rig.relays.replyPrefix = "receipts."
	rig.relays.onReply(&natsgo.Msg{Subject: "receipts.ses_floor.old", Data: []byte(bus.RelayReplyDone)})
	requireCounts(t, rig.met, outcomeCounts{
		outcomeSeries(outcomeReceived): 1, handoverReceiptsMetric: 1, outcomeSeries(outcomeDone): 2,
		openReceiptsMetric: 0, awaitingReceiptMetric: 0,
	})
	if acker.acks.Load() != 0 || acker.naks.Load() != 0 {
		t.Fatal("a forgotten token answered the old consumer")
	}
	rig.relays.relayStarted(rig.run, bus.SessionConsumerStart{
		StreamID: nextStream, LastSeq: 10, PriorDelivered: 4, CreatedAt: created.Add(time.Hour),
	})
	rig.complete(nextStream, 4, 80)
	requireCounts(t, rig.met, outcomeCounts{
		outcomeSeries(outcomeReceived): 3, handoverReceiptsMetric: 1,
		outcomeSeries(outcomeRedelivered): 2, outcomeSeries(outcomeDone): 4,
	})
	makes(rig.relays, rig.run, bus.SessionConsumerStart{
		StreamID: nextStream, LastSeq: 10, CreatedAt: created.Add(2 * time.Hour),
	})
	rig.complete(nextStream, 5)
	makes(rig.relays, rig.run, bus.SessionConsumerStart{
		StreamID: nextStream, LastSeq: 6, CreatedAt: created.Add(3 * time.Hour),
	})
	rig.complete(nextStream, 7, 11)
	requireCounts(t, rig.met, outcomeCounts{
		outcomeSeries(outcomeReceived): 4, handoverReceiptsMetric: 3,
		outcomeSeries(outcomeRedelivered): 2, outcomeSeries(outcomeDone): 7,
		openReceiptsMetric: 0, awaitingReceiptMetric: 0,
	})
}

// An acknowledgement whose call returns after the relay started again puts its message back among
// the done ones, behind the floor that this start learned. A consumer made lower hands the message
// out again, and only the done ranges then keep it from being counted a second time.
func TestAMessageAcknowledgedBehindALearnedFloorCountsOnceWhenAConsumerStartsLower(t *testing.T) {
	t.Parallel()
	created := presenceStart.Add(-time.Hour)
	rig := newFloorRig(created)
	first := rig.frame(floorStream, 5)
	rig.reply(first, bus.RelayReplyReceived)
	held := rig.relays.messageHeld(rig.run, floorStream, 5)
	rig.relays.relayStarted(rig.run, bus.SessionConsumerStart{StreamID: floorStream, CreatedAt: created, AckFloor: 5, LastSeq: 5})
	rig.relays.acknowledged(held)
	rig.reply(first, bus.RelayReplyDone)
	want := outcomeCounts{outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeDone): 1}
	requireCounts(t, rig.met, want)
	makes(rig.relays, rig.run, bus.SessionConsumerStart{StreamID: floorStream, CreatedAt: created.Add(time.Hour), Created: true, StartSeq: 4, AckFloor: 3, LastSeq: 5})
	rig.complete(floorStream, 5)
	requireCounts(t, rig.met, want)
}

// A start that has messages put back can bring the relay what another relay framed, up to the
// later of the stream's end and the consumer's delivered position. A start that makes the consumer
// again after the stream lost messages reads a delivered position past the stream's end, and what
// is stored there since is new. A reader of the relay log takes the boundary from its records, so
// each raise that no other record tells has one of its own.
func TestWhichStartsRaiseARelaysBoundary(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                 string
		first, framed        bool
		start                bus.SessionConsumerStart
		received, handedOver float64
		raised, landed       uint64
		landedPrior          uint64
	}{
		{name: "kept, with messages put back", start: bus.SessionConsumerStart{Redeliver: true, Requeued: 1, LastSeq: 10, PriorDelivered: 20},
			received: 1, handedOver: 2, raised: 20},
		{name: "kept, with a message put back that this relay had framed", framed: true, start: bus.SessionConsumerStart{Redeliver: true, Requeued: 1, LastSeq: 20, PriorDelivered: 3},
			received: 1, handedOver: 2, raised: 20},
		{name: "kept, with its last message confirmed before it was put back", start: bus.SessionConsumerStart{Redeliver: true, LastSeq: 20, PriorDelivered: 3},
			received: 1, handedOver: 2, raised: 20},
		{name: "kept, with nothing unconfirmed", start: bus.SessionConsumerStart{LastSeq: 10, PriorDelivered: 20}, received: 3},
		{name: "a relay's first, with messages put back", first: true, start: bus.SessionConsumerStart{Redeliver: true, Requeued: 1, LastSeq: 10, PriorDelivered: 20},
			received: 1, handedOver: 2, raised: 20},
		{name: "a relay's first, with the stream's end past what is put back", first: true, start: bus.SessionConsumerStart{Redeliver: true, Requeued: 1, LastSeq: 20, PriorDelivered: 3},
			received: 1, handedOver: 2},
		{name: "kept, with messages put back, once this relay's own create landed", landed: 12, start: bus.SessionConsumerStart{Redeliver: true, Requeued: 1, LastSeq: 20, PriorDelivered: 3},
			received: 1, handedOver: 2, raised: 20},
		{name: "kept, with a message put back, once this relay's own create replaced a consumer that had delivered further", landed: 12, landedPrior: 9,
			start: bus.SessionConsumerStart{Redeliver: true, Requeued: 1, LastSeq: 20, PriorDelivered: 3}, received: 1, handedOver: 2, raised: 20},
		{name: "kept, with nothing unconfirmed, once this relay's own create landed", landed: 12, start: bus.SessionConsumerStart{LastSeq: 15},
			received: 2, handedOver: 1, raised: 12},
		{name: "made again after the stream lost messages", landed: 3, start: bus.SessionConsumerStart{Created: true, Redeliver: true, LastSeq: 3, PriorDelivered: 20},
			received: 2, handedOver: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			created := presenceStart.Add(-time.Hour)
			rig := newFloorRig(created)
			log, lines := newTestRelayLog(t)
			rig.relays.setLog(log)
			if row.first {
				rig.run = &relayRun{sessionID: rig.run.sessionID}
				rig.relays.relayFor(rig.run.sessionID, nil, rig.run, relayStartRegistration)
			}
			if row.framed {
				rig.frame(floorStream, 3)
			}
			row.start.StreamID, row.start.CreatedAt = floorStream, created
			var recreated []uint64
			if row.landed != 0 {
				row.start.CreatedAt, recreated = created.Add(time.Minute), []uint64{row.landed, max(row.landed, row.raised)}
				rig.relays.looks.look(rig.run.sessionID, consumerLook{by: lookRestart, relay: rig.run.relay.looks, runID: rig.run.id, steps: []bus.SessionConsumerStep{
					{Kind: bus.ConsumerReplaced, Prior: bus.SessionConsumerStart{Created: true, PriorDelivered: row.landedPrior}},
				}})
				createsOwn(rig.relays, rig.run, bus.SessionConsumerStart{CreatedAt: row.start.CreatedAt, StreamID: floorStream, LastSeq: row.landed})
			}
			started := rig.relays.relayStarted(rig.run, row.start)
			if started.PriorDelivered != row.start.PriorDelivered {
				t.Errorf("the pull after the start awaits messages up to %d, want up to %d, what the consumer had delivered when the start read it", started.PriorDelivered, row.start.PriorDelivered)
			}
			if position := rig.run.relay.positions[floorStream]; position.priorDelivered < max(row.landedPrior, row.start.PriorDelivered) {
				t.Errorf("the relay takes messages up to %d for ones sent before, want up to %d", position.priorDelivered, max(row.landedPrior, row.start.PriorDelivered))
			}
			rig.complete(floorStream, 3, 20, 21)
			requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): row.received, handoverReceiptsMetric: row.handedOver})
			var raised []uint64
			for _, record := range linesIn(lines.String(), relayLogRecord, map[string]any{"event": relayEventBoundaryRaised}) {
				raised = append(raised, recordNumber(t, record, "boundary"))
				if seq := recordNumber(t, record, "last_seq"); seq != row.start.LastSeq {
					t.Errorf("the raise's record names last_seq %d, want %d", seq, row.start.LastSeq)
				}
			}
			var read []uint64
			for _, record := range linesIn(lines.String(), relayLogRecord, map[string]any{"event": relayEventConsumerRecreated}) {
				read = append(read, recordNumber(t, record, "last_seq"), recordNumber(t, record, "boundary"))
			}
			if !slices.Equal(read, recreated) {
				t.Errorf("the relay log's recreations name last_seq and boundary %v, want %v", read, recreated)
			}
			if want := row.raised; (want == 0 && len(raised) != 0) || (want != 0 && !slices.Equal(raised, []uint64{want})) {
				t.Errorf("the relay log's raises name the boundaries %v, want %d alone, or none for 0", raised, want)
			}
		})
	}
}

// A registration's floor of the consumer the relay's start left standing prunes the record only
// once a frame crosses it: a message of the floor's stream above both its ack floor and the
// position the consumer had delivered when the registration read it. A copy queued ahead of that
// message, at or below that position, is judged against the done ranges the prune would drop, so
// it counts no second receipt or completion and prunes nothing. The message past the floor then
// drops the done ranges at or below the ack floor, and keeps the completion above it, and every
// message the session has not completed, below the floor too, with its open receipt.
func TestAFloorOfTheStartsConsumerPrunesOnceAFrameCrossesIt(t *testing.T) {
	t.Parallel()
	created := presenceStart.Add(-time.Hour)
	rig := newFloorRig(created)
	rig.complete(floorStream, 1, 3, 5)
	for _, seq := range []uint64{4, 6} {
		rig.reply(rig.frame(floorStream, seq), bus.RelayReplyReceived)
	}
	rig.frame(floorStream, 7)
	rig.complete(floorStream, 8)
	requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 6, outcomeSeries(outcomeDone): 4, openReceiptsMetric: 2})

	floor := relayConsumerFloor{streamID: floorStream, created: created, ackFloor: 5, delivered: 6}
	rig.offer(floor)
	if pending := rig.view().pending; pending != floor {
		t.Fatalf("the record holds the floor %+v pending, want %+v, the floor of its start's consumer", pending, floor)
	}
	for _, seq := range []uint64{5, 3} {
		rig.reply(rig.frame(floorStream, seq), bus.RelayReplyReceived, bus.RelayReplyDone)
	}
	rig.frame(floorStream, 6)
	rig.requireDone(t, "after copies at or below the consumer's delivered position", floorStream, seqRange{1, 1}, seqRange{3, 3}, seqRange{5, 5}, seqRange{8, 8})
	requireCounts(t, rig.met, outcomeCounts{
		outcomeSeries(outcomeReceived): 6, outcomeSeries(outcomeDone): 4, outcomeSeries(outcomeSent): 10, outcomeSeries(outcomeRedelivered): 3,
	})

	rig.frame(floorStream, 9)
	rig.requireDone(t, "after the first message past the floor", floorStream, seqRange{8, 8})
	if view := rig.view(); !slices.Equal(view.identities, []uint64{4, 6, 7, 9}) || view.open != 2 || !view.pending.created.IsZero() {
		t.Fatalf("after the first message past the floor the record holds unsettled messages %v, %d open receipts and the floor %+v pending; want 4, 6, 7 and 9, 2 and none",
			view.identities, view.open, view.pending)
	}
	requireCounts(t, rig.met, outcomeCounts{openReceiptsMetric: 2, outcomeSeries(outcomeSent): 11})
}

// A registration's floor, applied once a frame crosses it (floorPassedLocked), drops a settled
// message at or below its ack floor only once no client entry of it is open, as a start's floor
// does: the session's received opens an entry, and the edge's withheld done settles and
// acknowledges the message. The frame past the floor leaves the message in the record, so the
// session's done to the entry counts the completion. Control: a floor that drops every settled
// message at or below it leaves the done counting nothing.
func TestARegistrationsFloorPastAMessageKeepsItsOpenEntry(t *testing.T) {
	t.Parallel()
	created := presenceStart.Add(-time.Hour)
	rig := newFloorRig(created)
	held := rig.frame(floorStream, 5)
	rig.reply(held, bus.RelayReplyReceived)
	rig.relays.framesMu.Lock()
	rig.relays.replyCountedLocked(held.whole, held.relay, held.identity, bus.RelayReplyDone, true, true, true, withheldProjectNotHeld)
	rig.relays.acknowledgedLocked(held.relay, held.identity)
	rig.relays.framesMu.Unlock()
	rig.offer(relayConsumerFloor{streamID: floorStream, created: created, ackFloor: 5, delivered: 5})
	rig.frame(floorStream, 6)
	if view := rig.view(); !slices.Equal(view.kept, []uint64{5}) || !view.pending.created.IsZero() {
		t.Fatalf("after the frame past the floor the record keeps settled messages %v and holds the floor %+v pending; want 5, whose entry is open, and none",
			view.kept, view.pending)
	}
	rig.reply(held, bus.RelayReplyDone)
	requireCounts(t, rig.met, outcomeCounts{
		outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeDone): 1, refusalSeries(withheldProjectNotHeld): 1, openReceiptsMetric: 0,
	})
}

// An acknowledgement the relay sends outside a frame's answer ends the after-nak exception as one
// at an answer does. The edge's withheld done settles a message without acknowledging it, and the
// session's nak then marks the copy after it to count in nak. The relay withholds the next copy
// itself and acknowledges it (acknowledgeWithheld, then refuse, which finds the message settled),
// so a copy a RestartAtFloor replays below the message counts as a redelivery. Control: a refusal
// that records no acknowledgement of a settled message counts that copy in nak.
func TestAnAcknowledgementOfAWithheldCopyEndsTheAfterNakException(t *testing.T) {
	t.Parallel()
	rig := newFloorRig(presenceStart.Add(-time.Hour))
	held := rig.frame(floorStream, 5)
	rig.reply(held, bus.RelayReplyReceived)
	rig.relays.framesMu.Lock()
	rig.relays.replyCountedLocked(held.whole, held.relay, held.identity, bus.RelayReplyDone, true, true, true, withheldProjectNotHeld)
	rig.relays.framesMu.Unlock()
	rig.reply(held, bus.RelayReplyNak)
	rig.relays.refuse(rig.run, floorStream, bus.SessionMessage{StreamSeq: 5, StoredAt: presenceStoredAt(5)}, "", withheldProjectNotHeld, true,
		rig.relays.messageHeld(rig.run, floorStream, 5))
	rig.frame(floorStream, 5)
	requireCounts(t, rig.met, outcomeCounts{
		outcomeSeries(outcomeSent): 2, outcomeSeries(outcomeRedelivered): 1, outcomeSeries(outcomeNak): 1,
	})
}

// A registration of a new delivery epoch reaches the relay through its loop (apply), which reads
// the epoch's receiver from the session registry. The edge's withheld done settles and acknowledges
// the message, and the session's received then opens the client's entry. A new epoch of another
// receiver is a new client instance, so it closes the session's open entries, and the floor the
// restarted run reads then drops the message from the record; a new epoch of the same receiver, a
// reconnect, closes none, so that floor keeps it. Control: a loop that records no receiver closes
// no entry, and the floor keeps the message after the replacement too.
func TestANewEpochOfAnotherReceiverClosesTheSessionsOpenEntries(t *testing.T) {
	t.Parallel()
	epoch := func(receiver string) string { return bus.FirstHandlingEpochPrefix + receiver + "." + uuid.NewString() }
	for _, row := range []struct {
		name, sessionID string
		replaced        bool
	}{
		{"a new receiver", "ses_receiver_replaced", true},
		{"the same receiver", "ses_receiver_reconnected", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeOutcomeRig(t)
			rig.relays.setOwned(true)
			standIn := startSessionStandIn(t, rig.url, row.sessionID, nil)
			receiver := uuid.NewString()
			rig.subscribe(t, consumerRegistration(row.sessionID, epoch(receiver)))
			rig.awaitStarted(t, row.sessionID)
			item, seq := storeAs(t, rig.relayRig, row.sessionID, "receiver-")
			frame := standIn.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{frame}, item)
			withheld := natsgo.NewMsg(frame.msg.Reply)
			withheld.Data = []byte(bus.RelayReplyDone)
			withheld.Header.Set(relayHeaderAnswer, relayAnswerWithheld)
			withheld.Header.Set(relayHeaderAnswerReason, withheldProjectNotHeld)
			if err := standIn.conn.PublishMsg(withheld); err != nil {
				t.Fatalf("withhold the frame: %v", err)
			}
			standIn.reply(frame, bus.RelayReplyReceived)
			awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 1})
			awaitAcked(t, rig.consumers, row.sessionID, seq)
			awaitSessionConsumerStored(t, rig.harness.client.Conn, row.sessionID)
			if row.replaced {
				receiver = uuid.NewString()
			}
			rig.subscribe(t, consumerRegistration(row.sessionID, epoch(receiver)))
			next, _ := storeAs(t, rig.relayRig, row.sessionID, "receiver-next-")
			requireFrames(t, standIn.receive(t, 1), next)
			view, _ := rig.relayOf(row.sessionID)
			if kept := slices.Contains(view.kept, seq); kept == row.replaced {
				t.Fatalf("after the new epoch's floor read the record keeps settled messages %v, want %d kept: %t", view.kept, seq, !row.replaced)
			}
		})
	}
}

// A floor prunes nothing where it does not name the consumer the relay's latest start left
// standing on the stream of the message past it: a floor of a consumer created again since the
// start, whose read says nothing of the frames the start's consumer still has queued; a floor that
// names no consumer; a floor a later start dropped, a start pruning to its own; and, for a frame of
// the relay's stream, a floor of another stream, which prunes that stream alone. In each, a message
// past the floor comes, then a copy of a message completed before it, which counts no second
// receipt or completion.
func TestAFloorOfAnotherConsumerOrStreamOrOneAStartDroppedPrunesNothing(t *testing.T) {
	t.Parallel()
	const otherStream = "stream-floor-other"
	created := presenceStart.Add(-time.Hour)
	for _, row := range []struct {
		name   string
		before func(*floorRig)
		after  func(*testing.T, *floorRig)
	}{
		{name: "a floor of the consumer created again since the start", before: func(rig *floorRig) {
			rig.offer(relayConsumerFloor{streamID: floorStream, created: created.Add(time.Minute), ackFloor: 8, delivered: 8})
		}},
		{name: "a floor that names no consumer", before: func(rig *floorRig) {
			rig.offer(relayConsumerFloor{streamID: floorStream, ackFloor: 8, delivered: 8})
		}},
		{name: "a floor a later start of the same consumer dropped", before: func(rig *floorRig) {
			rig.offer(relayConsumerFloor{streamID: floorStream, created: created, ackFloor: 8, delivered: 8})
			rig.start(created)
		}},
		{name: "a floor of another stream, refused though it names the relay's consumer", before: func(rig *floorRig) {
			rig.complete(otherStream, 5)
			rig.offer(relayConsumerFloor{streamID: otherStream, created: created, ackFloor: 8, delivered: 8})
		}, after: func(t *testing.T, rig *floorRig) {
			rig.requireDone(t, "after a message of the relay's stream past another stream's floor", otherStream, seqRange{5, 5})
			rig.frame(otherStream, 9)
			rig.requireDone(t, "after a message of that other stream past its floor", otherStream, seqRange{5, 5})
			rig.requireDone(t, "after a message of another stream past that stream's floor", floorStream, seqRange{5, 5})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newFloorRig(created)
			rig.complete(floorStream, 5)
			row.before(rig)
			rig.frame(floorStream, 9)
			received, done := seriesValue(t, rig.met, outcomeSeries(outcomeReceived)), seriesValue(t, rig.met, outcomeSeries(outcomeDone))
			rig.reply(rig.frame(floorStream, 5), bus.RelayReplyReceived, bus.RelayReplyDone)
			rig.requireDone(t, "after a message past the floor and a copy of a completed message", floorStream, seqRange{5, 5})
			requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): received, outcomeSeries(outcomeDone): done, outcomeSeries(outcomeRedelivered): 1})
			if row.after != nil {
				row.after(t, rig)
			}
		})
	}
}

// A floor of the same consumer and stream offered while one is pending, before a frame crossed it,
// leaves the pending one: the first message the consumer delivered after the first read crosses
// it, though that message lies at or below the position the later read names. Taken in its place,
// each offered floor would move the crossing ahead of a pass that lags its consumer by the
// deliveries between two offers at every offer, and no floor would be applied. Once the pending
// floor is applied, the next offer's is taken, and the message past it prunes again.
func TestAFloorOfferedWhileOneIsPendingLeavesThePendingOneToBeCrossed(t *testing.T) {
	t.Parallel()
	created := presenceStart.Add(-time.Hour)
	rig := newFloorRig(created)
	rig.complete(floorStream, 1, 3, 5)
	first := relayConsumerFloor{streamID: floorStream, created: created, ackFloor: 5, delivered: 5}
	rig.offer(first)
	rig.offer(relayConsumerFloor{streamID: floorStream, created: created, ackFloor: 9, delivered: 11})
	if pending := rig.view().pending; pending != first {
		t.Fatalf("after a second floor the record holds %+v pending, want the first, %+v, which no frame crossed yet", pending, first)
	}
	rig.complete(floorStream, 7)
	rig.requireDone(t, "after the first message past the first floor", floorStream, seqRange{7, 7})
	if pending := rig.view().pending; !pending.created.IsZero() {
		t.Fatalf("after the first message past the first floor the record holds %+v pending, want none", pending)
	}
	rig.complete(floorStream, 9)
	next := relayConsumerFloor{streamID: floorStream, created: created, ackFloor: 9, delivered: 11}
	rig.offer(next)
	if pending := rig.view().pending; pending != next {
		t.Fatalf("after the pending floor was applied the record holds %+v pending, want the next offer's, %+v", pending, next)
	}
	rig.complete(floorStream, 11)
	rig.requireDone(t, "after a message at the next floor's delivered position", floorStream, seqRange{7, 7}, seqRange{9, 9}, seqRange{11, 11})
	rig.complete(floorStream, 13)
	rig.requireDone(t, "after the first message past the next floor", floorStream, seqRange{11, 11}, seqRange{13, 13})
}

// The relay loop's notice of a session keeps the floor a registration handed on across the
// notices after it that carry none, until the loop takes it: a registration whose call created the
// consumer, a role claim and a cache change each leave it, so none of them hides the one floor a
// running relay could prune to.
func TestANoticeKeepsARegistrationsFloorAcrossNoticesThatCarryNone(t *testing.T) {
	t.Parallel()
	m := &sessionRelays{events: map[string]relayNotice{}, wake: make(chan struct{}, 1)}
	const sessionID = "ses_floor_notice"
	floor := relayConsumerFloor{streamID: floorStream, created: presenceStart, ackFloor: 5, delivered: 6}
	m.registered(sessionID, false, 1, floor)
	m.registered(sessionID, false, 2, relayConsumerFloor{})
	m.registered(sessionID, false, 3, relayConsumerFloor{})
	m.enqueue(sessionID, relayCheck, 0, relayConsumerFloor{})
	if notice := m.events[sessionID]; notice.floor != floor || notice.woke != 3 {
		t.Fatalf("the notice holds the floor %+v woken at %d, want %+v, the registration's floor the notices after it left, woken at 3", notice.floor, notice.woke, floor)
	}
}

// A relay's end drops its record: its open receipts, its messages awaiting a receipt and its owed
// messages leave the gauges, and the tokens of its forgotten frames go.
func TestARelaysEndDropsItsIdentityRecord(t *testing.T) {
	t.Parallel()
	rig := startOutcomeRig(t)
	const sessionID = "ses_outcome_dropped"
	standIn, open := rig.openReceipt(t, sessionID)
	run := rig.runOf(t, open)
	rig.fake.Set(time.Now())
	rig.fake.Advance(time.Minute)
	rig.pauseOn(t, standIn, sessionID)
	requireCounts(t, rig.met, outcomeCounts{openReceiptsMetric: 1, awaitingReceiptMetric: 1})
	if owed := seriesValue(t, rig.met, owedSeries(recipientLive)); owed < time.Minute.Seconds() {
		t.Fatalf("%s = %g while the relay owes two messages, the older a minute old on its clock, want at least 60", owedSeries(recipientLive), owed)
	}
	rig.relays.setOwned(false)
	awaitEnded(t, run)
	awaitCounts(t, rig.met, outcomeCounts{openReceiptsTotalMetric: 1, openReceiptsMetric: 0, awaitingReceiptMetric: 0, owedSeries(recipientLive): 0})
	rig.relays.framesMu.Lock()
	records, forgotten := len(rig.relays.records), len(rig.relays.forgotten)
	rig.relays.framesMu.Unlock()
	if records != 0 || forgotten != 0 {
		t.Fatalf("after the relay's end the relays hold %d records and %d forgotten tokens, want none", records, forgotten)
	}
}

// The awaiting gauge counts distinct stored messages framed with no receipt: a copy a pause's
// probe sends again counts once, a receipt takes its message off, a copy the restart after it sends
// again counts once, and so does a completion.
func TestTheAwaitingReceiptGaugeCountsDistinctMessagesNotCopies(t *testing.T) {
	t.Parallel()
	rig := startOutcomeRig(t)
	const sessionID = "ses_outcome_awaiting"
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.register(t, sessionID)
	rig.awaitStarted(t, sessionID)
	rig.answerFirst(t, standIn, sessionID)
	first, _ := storeAs(t, rig.relayRig, sessionID, "manual-")
	second, _ := storeAs(t, rig.relayRig, sessionID, "manual-")
	requireFrames(t, standIn.receive(t, 2), first, second)
	awaitCounts(t, rig.met, outcomeCounts{awaitingReceiptMetric: 2, outcomeSeries(outcomeSent): 3})
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	expireReceiptWait(t, rig.fake)
	deadline := rig.fake.Now().Add(relayPauseFirst)
	rig.fake.AwaitArmedAt(t, "the relay's pause backoff in waitPause", deadline)
	rig.fake.Set(deadline)
	probe := standIn.receive(t, 1)
	requireFrames(t, probe, first)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): 4, outcomeSeries(outcomeRedelivered): 1})
	requireCounts(t, rig.met, outcomeCounts{awaitingReceiptMetric: 2})
	standIn.reply(probe[0], bus.RelayReplyReceived)
	awaitCounts(t, rig.met, outcomeCounts{awaitingReceiptMetric: 1, openReceiptsMetric: 1})
	copies := standIn.receive(t, 2)
	requireFrames(t, copies, first, second)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): 6, outcomeSeries(outcomeRedelivered): 3})
	requireCounts(t, rig.met, outcomeCounts{awaitingReceiptMetric: 1})
	standIn.reply(copies[1], bus.RelayReplyDone)
	awaitCounts(t, rig.met, outcomeCounts{awaitingReceiptMetric: 0, openReceiptsMetric: 1})
}

// The oldest owed age reads by the state of the session a message is owed to: a message owed to a
// live session counts under live, one owed to a session past its live window under unresponsive,
// each its age on the relay's clock, and a completion takes it off.
func TestTheOldestOwedAgeIsReportedForLiveAndForUnresponsiveRecipients(t *testing.T) {
	t.Parallel()
	rig := startOutcomeRig(t)
	const quiet, live = "ses_outcome_owed_quiet", "ses_outcome_owed_live"
	stored := time.Now()
	rig.openReceipt(t, quiet)
	rig.harness.sessionClock.Advance(session.LiveWindow + time.Second)
	if _, state := rig.harness.sessions.Lookup(quiet); state != session.Unresponsive {
		t.Fatalf("%s reads %s past its live window, want unresponsive", quiet, state)
	}
	liveIn, liveFrame := rig.openReceipt(t, live)
	requireCounts(t, rig.met, outcomeCounts{owedSeries(recipientLive): 0, owedSeries(recipientUnresponsive): 0, owedSeries(metrics.Other): 0})

	const aged = time.Minute
	rig.fake.Set(time.Now())
	rig.fake.Advance(aged)
	bound := (aged + time.Since(stored) + time.Second).Seconds()
	for _, state := range []string{recipientLive, recipientUnresponsive} {
		if owed := seriesValue(t, rig.met, owedSeries(state)); owed < aged.Seconds() || owed > bound {
			t.Fatalf("%s = %g, want the age on the relay's clock of the message owed, at least %g and at most %g", owedSeries(state), owed, aged.Seconds(), bound)
		}
	}
	liveIn.reply(liveFrame, bus.RelayReplyDone)
	awaitCounts(t, rig.met, outcomeCounts{owedSeries(recipientLive): 0})
	if owed := seriesValue(t, rig.met, owedSeries(recipientUnresponsive)); owed < aged.Seconds() {
		t.Fatalf("%s = %g once the live session completed its message, want the unresponsive one's age still", owedSeries(recipientUnresponsive), owed)
	}
}

// A connection probe (probeSessionConnection), on a reply subject of its own, is no frame of a
// session relay: it does not count as sent, and the relay's own frame after it counts one.
func TestConnectionProbesAreNotCountedAsSent(t *testing.T) {
	t.Parallel()
	rig := startOutcomeRig(t)
	const sessionID = "ses_outcome_not_sent"
	rig.register(t, sessionID)
	rig.awaitStarted(t, sessionID)
	received := make(chan *natsgo.Msg, 8)
	conn := testnats.Connect(t, rig.url)
	if _, err := conn.Subscribe(bus.DeliverSubject(sessionID), func(msg *natsgo.Msg) {
		if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
			_ = msg.Respond([]byte(bus.RelayReplyDone))
		}
		received <- msg
	}); err != nil {
		t.Fatalf("subscribe %s's relay subject: %v", sessionID, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	ctx := testwait.Context(t)
	if !probeSessionConnection(ctx, clock.Real(), rig.harness.client, sessionID, logging.New("test")) {
		t.Fatal("the probe read the session stopped while it holds its relay subject")
	}
	testwait.Receive(t, "the connection probe", received)
	item, _ := storeAs(t, rig.relayRig, sessionID, "manual-")
	frame := testwait.Receive(t, "the relay's frame", received)
	if !strings.Contains(string(frame.Data), item.EventID) {
		t.Fatalf("the relay subject's next message is %s, want the frame of %s", frame.Data, item.EventID)
	}
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): 1})
}

// A session record that lapses out of the bucket while its consumer stays is no expiry: the relay
// ends and hands its frames back to that consumer, which holds them for the session's next
// registration, and no expiry counts, whatever the reason.
func TestALapsedRecordWhoseConsumerStaysCountsNoExpiry(t *testing.T) {
	t.Parallel()
	rig, clock := sessionClockRig(t)
	rig.relays.setOwned(true)
	const sessionID = "ses_outcome_lapsed"
	_, open := rig.openReceipt(t, sessionID)
	run := rig.runOf(t, open)
	lapse(rig, clock)
	awaitEnded(t, run)
	awaitCounts(t, rig.met, outcomeCounts{openReceiptsTotalMetric: 1})
	if _, err := rig.consumers.Info(testwait.Context(t), sessionID); err != nil {
		t.Fatalf("the consumer of the lapsed session: %v, want it standing", err)
	}
	want := outcomeCounts{outcomeSeries(outcomeExpired): 0}
	for _, reason := range append(slices.Clone(deliveryExpiryReasons), metrics.Other) {
		want[expirySeries(reason)] = 0
	}
	requireCounts(t, rig.met, want)
}

// Every delete of a session's consumer counts what that consumer still owed, expired under
// session_gone, from the info it deleted on: the clean stop's, the reaper's and the sweep's; a
// delete that found no consumer took nothing and counts nothing.
func TestEveryConsumerDeleteCountsWhatItsConsumerOwed(t *testing.T) {
	t.Parallel()
	const owed = 2
	rows := []struct {
		name   string
		delete func(t *testing.T, rig *sweepRig, sessionID string)
		want   float64
	}{
		{"the clean stop", func(t *testing.T, rig *sweepRig, sessionID string) {
			recorder := httptestDelete(t, rig.mux, "/v1/sessions/"+sessionID)
			if recorder/100 != 2 {
				t.Fatalf("the clean stop of %s answered %d", sessionID, recorder)
			}
		}, owed},
		{"the reaper", func(t *testing.T, rig *sweepRig, sessionID string) {
			rig.now.advance(sweepLapse)
			if !rig.deps.consumers.deleteConsumer(testwait.Context(t), rig.deps, sessionID, nil) {
				t.Fatalf("the reaper's delete of %s's consumer deleted nothing", sessionID)
			}
		}, owed},
		{"the sweep", func(t *testing.T, rig *sweepRig, _ string) {
			rig.now.advance(sweepLapse)
			rig.sweep.pass(testwait.Context(t))
		}, owed},
		{"a delete that found no consumer", func(t *testing.T, rig *sweepRig, _ string) {
			if !rig.deps.consumers.deleteConsumer(testwait.Context(t), rig.deps, "ses_outcome_never_registered", nil) {
				t.Fatal("a delete of a session with no consumer did not go through")
			}
		}, 0},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSweepRig(t)
			met := metrics.New()
			rig.deps.consumers.outcomes = newDeliveryOutcomes(met)
			const sessionID = "ses_outcome_deleted"
			rig.register(t, sessionID)
			for range owed {
				publish(t, rig.harness.client, newEnvelope("agent", contracts.LegacyAgentSubject(sessionID), "owed"))
			}
			testwait.Until(t, fmt.Sprintf("the consumer of %s to owe %d messages", sessionID, owed), func() (uint64, bool) {
				info, err := rig.consumers.Info(testwait.Context(t), sessionID)
				if err != nil {
					return 0, false
				}
				return info.NumPending, info.NumPending == owed
			})
			row.delete(t, rig, sessionID)
			if row.want > 0 {
				awaitCounts(t, met, outcomeCounts{expirySeries(expirySessionGone): row.want, outcomeSeries(outcomeExpired): row.want})
				rig.requireNoConsumer(t, sessionID)
				return
			}
			requireCounts(t, met, outcomeCounts{expirySeries(expirySessionGone): 0, outcomeSeries(outcomeExpired): 0})
		})
	}
}

func httptestDelete(t *testing.T, mux http.Handler, path string) int {
	t.Helper()
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodDelete, path, nil))
	return recorder.Code
}

// Every value of each fixed list of D1's delivery series has a row that makes its event at its
// source and holds the series to it, the socket bridge's marked answer and a forged message that is
// delivered twice among them; a value with no row fails, and so does a row of no value.
func TestEveryDeliveryOutcomeIsCountedAtItsSource(t *testing.T) {
	t.Parallel()
	type sourceRow struct {
		source string
		run    func(t *testing.T)
	}
	rows := map[string]sourceRow{
		"outcome/" + outcomeSent: {"a frame a session relay published (publishFrame)", func(t *testing.T) {
			rig, _, _ := sentFrame(t)
			requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): 1, outcomeSeries(outcomeReceived): 0})
		}},
		"outcome/" + outcomeReceived: {"the session's first received (onReply)", func(t *testing.T) {
			rig, standIn, frame := sentFrame(t)
			standIn.reply(frame, bus.RelayReplyReceived)
			awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 1})
		}},
		"outcome/" + outcomeDone: {"the session's first done (onReply)", func(t *testing.T) {
			rig, standIn, frame := sentFrame(t)
			standIn.reply(frame, bus.RelayReplyDone)
			awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 1})
		}},
		"outcome/" + outcomeNak: {"the session's nak (onReply)", func(t *testing.T) {
			rig, standIn, frame := sentFrame(t)
			standIn.reply(frame, bus.RelayReplyNak)
			awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeNak): 1})
		}},
		"outcome/" + outcomeRedelivered: {"a copy a pause's probe sent again (probeNATS)", func(t *testing.T) {
			rig, standIn, _ := sentFrame(t)
			awaitSessionConsumerStored(t, rig.harness.client.Conn, "ses_outcome_source")
			expireReceiptWait(t, rig.fake)
			deadline := rig.fake.Now().Add(relayPauseFirst)
			rig.fake.AwaitArmedAt(t, "the relay's pause backoff in waitPause", deadline)
			rig.fake.Set(deadline)
			standIn.receive(t, 1)
			awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeRedelivered): 1, outcomeSeries(outcomeSent): 2})
		}},
		"outcome/" + outcomeRefused: {"the done that settles a message by the notice sent in its place (noticeSettledLocked)", tooLargeRow},
		"outcome/" + outcomeExpired: {"a consumer the clean stop deleted (deleteConsumer)", func(t *testing.T) {
			met := sessionGoneRow(t)
			requireCounts(t, met, outcomeCounts{outcomeSeries(outcomeExpired): 2})
		}},
		"outcome/" + outcomeDeadLetter: {"a kept role copy's stored dead letter (reportKeptCopyEnd)", func(t *testing.T) {
			met := keptHourRow(t)
			requireCounts(t, met, outcomeCounts{outcomeSeries(outcomeDeadLetter): 1})
		}},
		"outcome/" + outcomeGap: {"a registration answer that tells its resume point's gap (answerRegistration)", func(t *testing.T) {
			rig := newOutcomeRig(t)
			const sessionID = "ses_outcome_source_gap"
			gone := purgedSession(t, rig, sessionID)
			answer := rig.subscribe(t, consumerResumeRegistration(sessionID, "epoch-1", rig.streamID(t), gone[0]))
			if answer.Delivery == nil || answer.Delivery.Gap == nil || !*answer.Delivery.Gap {
				t.Fatalf("answer %s, want gap true", answer.raw)
			}
			requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeGap): 1})
		}},

		"refusal/" + refusalTooLarge:        {"the done that settles a message by the notice sent in its place (noticeSettledLocked)", tooLargeRow},
		"refusal/" + withheldNotInProject:   {"the edge relay's verdict on a repository not in the project (acknowledgeWithheld)", edgeRefusalRow(withheldNotInProject)},
		"refusal/" + withheldProjectNotHeld: {"the edge relay's verdict on another project's frame (acknowledgeWithheld)", edgeRefusalRow(withheldProjectNotHeld)},
		"refusal/" + withheldAmbiguousKey:   {"the edge relay's verdict on a frame readers disagree on (acknowledgeWithheld)", edgeRefusalRow(withheldAmbiguousKey)},
		"refusal/" + withheldPrototypeKey:   {"the edge relay's verdict on a frame with a __proto__ key (acknowledgeWithheld)", edgeRefusalRow(withheldPrototypeKey)},
		"refusal/" + withheldDispatchProjectUnread: {"the edge relay's verdict on a Dispatch frame of no project (acknowledgeWithheld)",
			edgeRefusalRow(withheldDispatchProjectUnread)},
		"refusal/" + withheldAnswerUnknown: {"the edge relay's verdict on a GitHub frame with no fresh answer (acknowledgeWithheld)", edgeRefusalRow(withheldAnswerUnknown)},
		"refusal/" + withheldPrivateProject: {"the private-project rule's verdict on a frame of a private project the token does not name (acknowledgeWithheld)",
			privateRefusalRow(withheldPrivateProject)},
		"refusal/" + withheldFrameUnread: {"the private-project rule's verdict on an agent-subject frame no read can place (acknowledgeWithheld)",
			privateRefusalRow(withheldFrameUnread)},
		"refusal/" + withheldAnotherSessionForm:       {"the relay's verdict on a copy of another session's per-session form (judgeCheckedFrame)", ownSubjectRefusalRow(withheldAnotherSessionForm)},
		"refusal/" + withheldSessionList:              {"the relay's verdict on a session's own list, which its filter still takes in (judgeCheckedFrame)", ownSubjectRefusalRow(withheldSessionList)},
		"refusal/forged_source":                       {"the relay's source judgment before the stored-frame door's (sourceVerdict)", sourceRefusalRow("forged_source")},
		"refusal/" + topicMismatchReason:              {"the relay's stored-topic judgment before the stored-frame door's (sourceVerdict)", sourceRefusalRow(topicMismatchReason)},
		"refusal/" + copyrules.ForgedTopic:            {"the relay's verdict on a frame whose topic or role mark names what its stored subject does not (relayNATS)", ownSubjectRefusalRow(copyrules.ForgedTopic)},
		"refusal/" + copyrules.LaneRefusedHeaderBlock: {"the relay's verdict on a lane message whose header block names two ids (laneVerdict)", ownSubjectRefusalRow(copyrules.LaneRefusedHeaderBlock)},
		"refusal/" + copyrules.LaneRefusedDirectGet:   {"the relay's verdict on a lane message that is a direct get's answer (laneVerdict)", ownSubjectRefusalRow(copyrules.LaneRefusedDirectGet)},
		"refusal/" + copyrules.LaneRefusedMessageID:   {"the relay's verdict on a lane message with no writer's id (laneVerdict)", ownSubjectRefusalRow(copyrules.LaneRefusedMessageID)},
		"refusal/socket": {"the socket bridge's marked answer (relaySocket.withhold, onReply)", func(t *testing.T) {
			rig, frames := socketRefusal(t)
			testwait.Receive(t, "the socket's refused frame", frames)
			awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeRefused): 1, refusalSeries(withheldProjectNotHeld): 1})
			requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeReceived): 0, outcomeSeries(outcomeDone): 0, outcomeSeries(outcomeNak): 0})
		}},
		"refusal/forged_again": {"the relay's verdict on a forged message that the server delivers twice, its first acknowledgement lost (relayNATS)", func(t *testing.T) {
			const sessionID = "ses_outcome_forged_again"
			url := testnats.URL(t)
			proxy := testnats.StartProxy(t, url)
			rig := newOutcomeRigOnAStillBus(t, url, proxy.URL())
			rig.relays.delivery.consumers.SetAckWait(laneRedeliveryAckWait)
			rig.relays.setOwned(true)
			standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
			rig.register(t, sessionID)
			rig.awaitStarted(t, sessionID)
			held := proxy.Withhold("", "+ACK")
			t.Cleanup(held.Release)
			subject := contracts.AgentSubject("INFRA", sessionID)
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+"INFRA.reviewer", "outcome-forged-again-"+id.New())
			if _, err := rig.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item)); err != nil {
				t.Fatalf("store the forged message on %s: %v", subject, err)
			}
			testwait.Eventually(t, "the relay to refuse the forged message's second delivery", func() bool {
				return len(linesIn(rig.harness.logs.String(), "listener withheld a frame from a session", map[string]any{"subject": subject, "reason": copyrules.ForgedTopic})) >= 2
			})
			held.Release()
			marker, markerSeq := storeAs(t, rig.relayRig, sessionID, "marker-")
			standIn.noneBefore(t, marker)
			awaitAcked(t, rig.consumers, sessionID, markerSeq)
			awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): 1, outcomeSeries(outcomeDone): 1})
			requireCounts(t, rig.met, outcomeCounts{
				outcomeSeries(outcomeRefused): 1, refusalSeries(copyrules.ForgedTopic): 1, awaitingReceiptMetric: 0, openReceiptsMetric: 0,
			})
		}},

		"expiry/" + string(expiryKeptHour): {"a kept role copy dropped at its hour (keptRoleDroppedReport)", func(t *testing.T) {
			met := keptHourRow(t)
			requireCounts(t, met, outcomeCounts{expirySeries(expiryKeptHour): 1, outcomeSeries(outcomeExpired): 1})
		}},
		"expiry/" + string(expiryStreamRemoved): {"the presence observer's cycle (presenceObserver.cycle)", func(t *testing.T) {
			rig, _, frame := sentFrame(t)
			if err := rig.harness.client.JS().PurgeStream(bus.Stream, natsgo.Context(testwait.Context(t))); err != nil {
				t.Fatalf("purge the stream of the framed message %d: %v", frame.seq, err)
			}
			observer := newPresenceObserver(rig.relays, streamPresenceReads{consumers: rig.deps.consumers.consumers, client: rig.harness.client}, rig.harness.config.logger)
			observer.cycle(testwait.Context(t))
			requireCounts(t, rig.met, outcomeCounts{expirySeries(expiryStreamRemoved): 1, outcomeSeries(outcomeExpired): 1})
		}},
		"expiry/" + string(expirySessionGone): {"a consumer the clean stop deleted (deleteConsumer)", func(t *testing.T) {
			met := sessionGoneRow(t)
			requireCounts(t, met, outcomeCounts{expirySeries(expirySessionGone): 2})
		}},
	}
	var keys []string
	for _, value := range deliveryOutcomeValues {
		keys = append(keys, "outcome/"+value)
	}
	for _, value := range deliveryRefusalReasons {
		keys = append(keys, "refusal/"+value)
	}
	keys = append(keys, "refusal/socket", "refusal/forged_again")
	for _, value := range deliveryExpiryReasons {
		keys = append(keys, "expiry/"+value)
	}
	for key := range rows {
		if !slices.Contains(keys, key) {
			t.Errorf("the row %s is of no value of the lists", key)
		}
	}
	for _, key := range keys {
		row, ok := rows[key]
		if !ok {
			t.Errorf("%s has no row naming its source", key)
			continue
		}
		t.Run(key+": "+row.source, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

func sentFrame(t *testing.T) (*outcomeRig, *sessionStandIn, relayedFrame) {
	t.Helper()
	return sentFrameOver(t, newOutcomeRig(t))
}

func sentFrameOver(t *testing.T, rig *outcomeRig) (*outcomeRig, *sessionStandIn, relayedFrame) {
	t.Helper()
	rig.relays.setOwned(true)
	const sessionID = "ses_outcome_source"
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.register(t, sessionID)
	rig.awaitStarted(t, sessionID)
	item, _ := storeAs(t, rig.relayRig, sessionID, "manual-")
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, item)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): 1})
	return rig, standIn, frames[0]
}

func tooLargeRow(t *testing.T) {
	rig := newTooLargeOutcomeRig(t, "ses_outcome_too_large")
	notice := rig.notice(t)
	rig.standIn.reply(notice, bus.RelayReplyDone)
	rig.requireSettledBeforeFence(t, rig.standIn, rig.sessionID, rig.bandSeq)
	want := rig.after(outcomeCounts{sentOutcome: 2, receivedOutcome: 1, doneOutcome: 1, refusedOutcome: 1, tooLargeRefusal: 1})
	awaitCounts(t, rig.counted.met, want.of(sentOutcome))
	requireCounts(t, rig.counted.met, want)
}

func sessionGoneRow(t *testing.T) *metrics.Registry {
	t.Helper()
	rig := newSweepRig(t)
	met := metrics.New()
	rig.deps.consumers.outcomes = newDeliveryOutcomes(met)
	const sessionID = "ses_outcome_source_gone"
	rig.register(t, sessionID)
	for range 2 {
		publish(t, rig.harness.client, newEnvelope("agent", contracts.LegacyAgentSubject(sessionID), "owed"))
	}
	testwait.Until(t, "the consumer of "+sessionID+" to owe 2 messages", func() (uint64, bool) {
		info, err := rig.consumers.Info(testwait.Context(t), sessionID)
		if err != nil {
			return 0, false
		}
		return info.NumPending, info.NumPending == 2
	})
	if status := httptestDelete(t, rig.mux, "/v1/sessions/"+sessionID); status/100 != 2 {
		t.Fatalf("the clean stop of %s answered %d", sessionID, status)
	}
	awaitCounts(t, met, outcomeCounts{expirySeries(expirySessionGone): 2})
	return met
}

func keptHourRow(t *testing.T) *metrics.Registry {
	t.Helper()
	rig := newHourRig(t)
	met := metrics.New()
	outcomes := newDeliveryOutcomes(met)
	for _, l := range rig.listeners {
		l.cfg.outcomes = outcomes
		l.rewire(t)
	}
	const role, sender = "outcome-hour", "ses_outcome_hour_sender"
	held := rig.keep(role, listenerCopy(role, sender, "a copy whose hour ends with no holder"))
	rig.moveClock(time.Hour + time.Minute)
	rig.sweep()
	rig.waitDeadLetter(held)
	awaitCounts(t, met, outcomeCounts{outcomeSeries(outcomeDeadLetter): 1, expirySeries(expiryKeptHour): 1})
	return met
}

func edgeRefusalRow(reason string) func(t *testing.T) {
	return func(t *testing.T) {
		var met *metrics.Registry
		edge := newEdgeRigServing(t, []string{"PRIV"}, func(relays *sessionRelays) {
			met = metrics.New()
			outcomes := newDeliveryOutcomes(met)
			relays.delivery.outcomes = outcomes
			outcomes.follow(relays)
		})
		sessionID := "ses_outcome_edge_" + id.New()
		token := edge.personToken(sessionID, "PRIV")
		standIn := startSessionStandIn(t, edge.url, sessionID, answerByPrefix)
		own := contracts.LegacyAgentSubject(sessionID)
		var subject string
		var data []byte
		switch reason {
		case withheldNotInProject, withheldAnswerUnknown:
			requireStatus(t, edge.subscribe(t, token, sessionID, "notifications.github.acme.two.>"), http.StatusOK, "the registration of "+sessionID)
			if reason == withheldNotInProject {
				edge.tick(t)
				edge.repositories.answer("PRIV", "acme/pub")
				edge.tick(t)
			} else {
				edge.repositories.failWith(http.StatusServiceUnavailable)
				edge.clock.advance(edgeRepositoryAnswerLife + time.Second)
			}
			edge.storeGithubEvent(t, "acme/two", "pr.1")
		default:
			requireStatus(t, edge.subscribe(t, token, sessionID), http.StatusOK, "the registration of "+sessionID)
			subject = own
			switch reason {
			case withheldProjectNotHeld:
				data = ownerRouteFrame(t, "PUB", sessionID)
			case withheldDispatchProjectUnread:
				data = []byte(payloadJSON(t, contracts.Envelope{EventID: "dispatch-outcome", Source: "dispatch", Topic: own, DedupeKey: "dispatch-outcome",
					Payload: `{"type":"comment.created","actor":{"kind":"user","id":"alice"},"issue_key":null,"payload":{"body":"unplaced"}}`}))
			case withheldAmbiguousKey:
				data = []byte(`{"source":"agent","Source":"dispatch","topic":"` + own + `"}`)
			case withheldPrototypeKey:
				data = []byte(`{"source":"agent","topic":"` + own + `","__proto__":{"topic":"notifications.agent.ses_other"}}`)
			}
			if verdict := edgeFrameVerdict(edge.reader, []string{"PRIV"}, storedScope(sessionID, subject, data)); verdict.action != frameDrop || verdict.reason != reason {
				t.Fatalf("UNKNOWN: the row's frame is judged {action %d, reason %q}, want a drop under %s", verdict.action, verdict.reason, reason)
			}
			if _, err := edge.harness.client.JS().Publish(subject, data); err != nil {
				t.Fatalf("store the withheld frame: %v", err)
			}
		}
		marker := storePRIVEvent(t, edge.relayRig, sessionID, "done-")
		frames := standIn.receive(t, 1)
		requireFrames(t, frames, marker)
		awaitCounts(t, met, outcomeCounts{outcomeSeries(outcomeRefused): 1, refusalSeries(reason): 1})
		awaitCounts(t, met, outcomeCounts{outcomeSeries(outcomeSent): 1})
	}
}

func privateRefusalRow(reason string) func(t *testing.T) {
	return func(t *testing.T) {
		rig := newPrivateRig(t)
		const sessionID = "ses_outcome_private"
		standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
		requireStatus(t, rig.subscribe(t, rig.namedToken(sessionID, "INFRA"), sessionID, infraEvent), http.StatusOK, "the registration of "+sessionID)
		rig.makePrivate(t, "PRIV")
		own := contracts.LegacyAgentSubject(sessionID)
		data := []byte(`"for the session"`)
		if reason == withheldPrivateProject {
			data = ownerRouteFrame(t, "PRIV", sessionID)
		}
		if verdict := (&sessionRelays{sessions: rig.deps.sessions, private: rig.private}).privateWithholds(sessionID, bus.SessionMessage{Subject: own, Data: data}); verdict.action != frameDrop || verdict.reason != reason {
			t.Fatalf("UNKNOWN: the row's frame is judged {action %d, reason %q}, want a drop under %s", verdict.action, verdict.reason, reason)
		}
		if _, err := rig.harness.client.JS().Publish(own, data); err != nil {
			t.Fatalf("store the withheld frame: %v", err)
		}
		marker, _ := rig.storeEvent(t, infraEvent)
		standIn.noneBefore(t, marker)
		awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeRefused): 1, refusalSeries(reason): 1})
		awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): 1})
	}
}

func ownSubjectRefusalRow(reason string) func(t *testing.T) {
	return func(t *testing.T) {
		rig := startOutcomeRig(t)
		const sessionID, other = "ses_outcome_forms", "ses_outcome_forms_other"
		addStreamSubject(t, rig.harness.client.JS(), native.BrokerWakePrefix+">")
		standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", "notifications.dispatch.>"))
		subject, writer := brokerWakeOf(t, sessionID), writersID(t, native.BrokerWakeMessageID)
		header := natsgo.Header{natsgo.MsgIdHdr: {writer}}
		topic := contracts.LegacyAgentSubject(sessionID)
		switch reason {
		case withheldAnotherSessionForm:
			subject, header = formSubject(t, "INFRA", other), natsgo.Header{}
		case withheldSessionList:
			subject, header = native.SessionListPrefix+sessionID, natsgo.Header{}
			addStreamSubject(t, rig.harness.client.JS(), native.SessionListPrefix+">")
			rig.awaitStarted(t, sessionID)
			filterOnLists(t, rig.sessionConsumerRig, sessionID, subject)
		case copyrules.ForgedTopic:
			subject, header, topic = contracts.AgentSubject("INFRA", sessionID), natsgo.Header{}, contracts.RoleTopicPrefix+"INFRA.reviewer"
		case copyrules.LaneRefusedHeaderBlock:
			header[natsgo.MsgIdHdr] = []string{writer, writersID(t, native.BrokerWakeMessageID)}
		case copyrules.LaneRefusedDirectGet:
			header.Set(natsgo.JSStream, bus.Stream)
		case copyrules.LaneRefusedMessageID:
			header = natsgo.Header{natsgo.MsgIdHdr: {"publish." + id.New()}}
		}
		item := listenerTestEnvelope(topic, "outcome-refused-"+id.New())
		if _, err := rig.harness.client.JS().PublishMsg(&natsgo.Msg{Subject: subject, Header: header, Data: marshalListenerEnvelope(t, item)}); err != nil {
			t.Fatalf("store the refused message on %s: %v", subject, err)
		}
		marker, _ := storeAs(t, rig.relayRig, sessionID, "marker-")
		standIn.noneBefore(t, marker)
		awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeRefused): 1, refusalSeries(reason): 1})
		requireCounts(t, rig.met, outcomeCounts{refusalSeries("other"): 0})
	}
}

func sourceRefusalRow(reason string) func(t *testing.T) {
	return func(t *testing.T) {
		rig := sourceRuleRig(t, true)
		outcomes := newDeliveryOutcomes(rig.harness.metrics)
		rig.relays.delivery.outcomes = outcomes
		outcomes.follow(rig.relays)
		const sid = "ses_outcome_source_rule"
		standIn := startSessionStandIn(t, rig.url, sid, answerDone)
		rig.register(t, sid, nil)
		subject := contracts.AgentSubject("INFRA", sid)
		item := listenerTestEnvelope(subject, "source-outcome-"+id.New())
		if reason == "forged_source" {
			item.Source = "dispatch"
		} else {
			item.Topic = "notifications.team.another"
		}
		sourceRuleStore(t, rig.harness.client, subject, item, "")
		sourceRuleMarker(t, rig, standIn, sid)
		awaitCounts(t, rig.harness.metrics, outcomeCounts{outcomeSeries(outcomeRefused): 1, refusalSeries(reason): 1})
	}
}

func socketRefusal(t *testing.T) (*outcomeRig, <-chan *natsgo.Msg) {
	t.Helper()
	rig := newEdgeOutcomeRig(t)
	rig.relays.setOwned(true)
	const sessionID = "ses_outcome_socket"
	frames := forwardToSocket(t, rig.relayRig, sessionID, socketOver(t, rig.relayRig, sessionID, []string{"PRIV"}))
	rig.register(t, sessionID)
	rig.awaitStarted(t, sessionID)
	own := contracts.LegacyAgentSubject(sessionID)
	if _, err := rig.harness.client.JS().Publish(own, ownerRouteFrame(t, "PUB", sessionID)); err != nil {
		t.Fatalf("store PUB's frame: %v", err)
	}
	return rig, frames
}

// Every series this change adds to a listener takes each of its labels from a fixed list that
// holds other: the registration series and the delivery series, as main builds them
// (newListenerDeliverySeries).
func TestEveryNewListenerSeriesTakesItsLabelsFromAFixedList(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	newListenerDeliverySeries(met)
	rows := []metricstest.Row{
		{Name: registrationsRefusedMetric},
		{Name: sessionsWithoutConsumerMetric},
		{Name: consumerMissingMetric},
		{Name: consumerRestartsMetric},
		{Name: deliveryOutcomesMetric},
		{Name: deliveryRefusalsMetric},
		{Name: deliveryExpiriesMetric},
		{Name: handoverReceiptsMetric},
		{Name: openReceiptsTotalMetric},
		{Name: historyEvictedMetric},
		{Name: relayMovesMetric},
		{Name: openReceiptsMetric},
		{Name: awaitingReceiptMetric},
		{Name: owedOldestMetric},
		{Name: presenceBacklogMetric},
		{Name: expiryPlaceAgeMetric},
		{Name: expiryKnownFromAgeMetric},
		{Name: expiryFrontOverdueMetric},
	}
	if err := metricstest.CheckLabels(met, rows...); err != nil {
		t.Fatal(err)
	}
}

type loopGate struct {
	armed    atomic.Bool
	reached  chan struct{}
	released chan struct{}
	once     sync.Once
}

func newLoopGate(t *testing.T, relays *sessionRelays) *loopGate {
	gate := &loopGate{reached: make(chan struct{}), released: make(chan struct{})}
	relays.beforeOwnershipDrain = gate.hold
	t.Cleanup(gate.release)
	return gate
}

func (g *loopGate) hold() {
	if !g.armed.CompareAndSwap(true, false) {
		return
	}
	select {
	case g.reached <- struct{}{}:
		<-g.released
	case <-g.released:
	}
}

func (g *loopGate) release() { g.once.Do(func() { close(g.released) }) }

func (g *loopGate) holdLoop(t *testing.T, relays *sessionRelays) {
	t.Helper()
	g.armed.Store(true)
	relays.enqueue("ses_outcome_loop_wake_"+id.New(), relayCheck, 0, relayConsumerFloor{})
	testwait.Receive(t, "the relay loop to hold before its ownership drain", g.reached)
}

func ownershipLines(rig *outcomeRig, relaying bool) int {
	return len(linesIn(rig.harness.logs.String(), "session relays follow the receive-term election", map[string]any{"relaying": relaying}))
}

// A loss and a gain of the binding that reach the relay loop before one drain still end each relay
// of the lost binding once, before the gain's relays start: the loss latch (ownershipLost), which
// setOwned sets on a change to not owned and the loop drains with stopAll. A returned run's relay
// ends at once and a live run's at its exit; a loss and gain twice over end the old relay once, and
// the latest gain starts a relay of its own; a repeated boolean sets no latch and writes no line.
func TestTheLossLatchEndsEachOldRelayOnceBeforeOneLoopDrain(t *testing.T) {
	t.Parallel()
	coalesced := func(t *testing.T, returned bool, flips []bool) {
		rig := newOutcomeRig(t)
		gate := newLoopGate(t, rig.relays)
		rig.relays.setOwned(true)
		const sessionID = "ses_outcome_latch"
		standIn, open := rig.openReceipt(t, sessionID)
		standIn.silent.Store(true)
		old, _ := rig.relayOf(sessionID)
		run := rig.runOf(t, open)
		if returned {
			returnRun(t, relayEndCase{rig: rig, sessionID: sessionID, standIn: standIn, open: open})
		}
		gate.holdLoop(t, rig.relays)
		for _, owned := range flips {
			rig.relays.setOwned(owned)
		}
		rig.relays.eventsMu.Lock()
		lost := rig.relays.ownershipLost
		rig.relays.eventsMu.Unlock()
		if !lost {
			t.Fatal("the loss and the gain left no loss latch for the loop to drain")
		}
		gate.release()
		awaitEnded(t, run)
		awaitCounts(t, rig.met, outcomeCounts{openReceiptsTotalMetric: 1, openReceiptsMetric: 0})
		rig.awaitRelay(t, sessionID, "start for the gain", func(view relayView) bool { return view.id != old.id })
		requireCounts(t, rig.met, outcomeCounts{openReceiptsTotalMetric: 1})
	}
	t.Run("a live run's relay, false then true", func(t *testing.T) {
		t.Parallel()
		coalesced(t, false, []bool{false, true})
	})
	t.Run("a returned run's relay, false then true", func(t *testing.T) {
		t.Parallel()
		coalesced(t, true, []bool{false, true})
	})
	t.Run("false, true, false, true", func(t *testing.T) {
		t.Parallel()
		coalesced(t, false, []bool{false, true, false, true})
	})
	t.Run("a repeated boolean", func(t *testing.T) {
		t.Parallel()
		rig := newOutcomeRig(t)
		gate := newLoopGate(t, rig.relays)
		rig.relays.setOwned(true)
		const sessionID = "ses_outcome_latch_repeated"
		_, open := rig.openReceipt(t, sessionID)
		run := rig.runOf(t, open)
		gate.holdLoop(t, rig.relays)
		latch := func() (changed, lost bool) {
			rig.relays.eventsMu.Lock()
			defer rig.relays.eventsMu.Unlock()
			return rig.relays.ownershipChanged, rig.relays.ownershipLost
		}
		rig.relays.setOwned(true)
		if changed, lost := latch(); changed || lost || ownershipLines(rig, true) != 1 {
			t.Fatalf("a repeated true marked changed %t and lost %t and wrote %d lines relaying true, want neither and the one line of the first gain", changed, lost, ownershipLines(rig, true))
		}
		gate.release()
		rig.relays.setOwned(false)
		rig.relays.setOwned(false)
		awaitEnded(t, run)
		awaitCounts(t, rig.met, outcomeCounts{openReceiptsTotalMetric: 1, openReceiptsMetric: 0})
		if lines := ownershipLines(rig, false); lines != 1 {
			t.Fatalf("two falls wrote %d lines relaying false, want 1", lines)
		}
		requireCounts(t, rig.met, outcomeCounts{openReceiptsTotalMetric: 1})
	})
}

// A session on an edge listener answers its frames through the relay socket a replica serves: each
// receipt its client publishes over the socket counts once, at the owning relay, and not once for
// each hop. The relay judges frames by the registration's token, of INFRA and PRIV, and the first
// socket by its own token, of PRIV alone, so an INFRA frame passes the relay and not the socket. The
// socket gives it back, since the stored entry still names INFRA, and closes for a token that says
// so too. That answer is the socket's own: it grows no refused, received, done or nak, and the
// socket's counter counts no withheld frame. The session's next socket, of both projects, gets the
// frame. TestAWithheldRoleMessageCountsItsRefusalAndSendsNoReceipt has the marked answer of a socket
// that ends a frame.
func TestASocketWithheldAnswerIsNotASessionReceipt(t *testing.T) {
	t.Parallel()
	binary := relayFixtureListenerBinary(t)
	uri := testnats.URL(t)
	shared := startListenerProcess(t, binary, uri, "outcome-socket-shared")
	shared.waitHealthy(t)
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	edge := startEdgeListenerProcess(t, binary, uri, "outcome-socket-edge", "INFRA,PRIV", broker.Server.URL, edgeAccountToken, config.RelayLogEnvVar+"=1")
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the shared listener's output:\n%s", shared.Output.String())
			t.Logf("the edge listener's output:\n%s", edge.Output.String())
		}
	})
	edge.waitHealthy(t)

	const sessionID = "ses_outcome_socket_session"
	registration, socketToken := "access-token-of-"+sessionID, "socket-token-of-"+sessionID
	both := sessionAnswer(sessionID, "outside@example.com", caller.JKT())
	both.Projects = []string{"INFRA", "PRIV"}
	broker.Says(registration, both)
	priv := sessionAnswer(sessionID, "outside@example.com", caller.JKT())
	priv.Projects = []string{"PRIV"}
	broker.Says(socketToken, priv)

	origin := "http://127.0.0.1:" + strconv.Itoa(edge.port)
	open := func(token string) *relaySocketClient {
		t.Helper()
		signed := caller.Signed(t, http.MethodGet, origin+relaySocketPath(sessionID), token)
		header := http.Header{"Authorization": {signed.Header.Get("Authorization")}, "DPoP": {signed.Header.Get("DPoP")}}
		dialer := websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: testwait.UntilGiveUp(t)}
		conn, response, err := dialer.DialContext(testwait.Context(t), "ws://127.0.0.1:"+strconv.Itoa(edge.port)+relaySocketPath(sessionID), header)
		if err != nil {
			t.Fatalf("open the relay socket of %s: %v (%s)", sessionID, err, describeUpgrade(response))
		}
		client := startRelaySocketClient(t, conn)
		client.subscribeOwn(sessionID)
		return client
	}
	client := open(socketToken)
	if status, body := edgeProcessCall(t, caller, edge, registration, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1")); status != http.StatusOK {
		t.Fatalf("the session's registration: status %d %s", status, body)
	}
	awaitRelayRecords(t, edge.Output, relayEventStart, map[string]any{"session_id": sessionID}, 1)

	served := func(series string) float64 {
		status, body := callListener(t, edge.port, http.MethodGet, "/metrics", "")
		if status != http.StatusOK {
			t.Fatalf("/metrics answered %d", status)
		}
		value, _ := bodySeriesValue(body, series)
		return value
	}
	await := func(want outcomeCounts) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("the edge's /metrics to read %v", want), func() (string, bool) {
			var wrong []string
			for series, value := range want {
				if got := served(series); got != value {
					wrong = append(wrong, fmt.Sprintf("%s = %g, want %g", series, got, value))
				}
			}
			return strings.Join(wrong, "; "), len(wrong) == 0
		})
	}

	publisher := connectPublisher(t, uri)
	own := contracts.LegacyAgentSubject(sessionID)
	if _, err := publisher.JS().Publish(own, ownerRouteFrame(t, "PRIV", sessionID)); err != nil {
		t.Fatalf("store PRIV's frame: %v", err)
	}
	frame := client.next(20 * time.Second)
	if frame.Op != "msg" {
		t.Fatalf("the socket sent %s, want PRIV's frame", frame.raw)
	}
	client.pub(frame.Reply, bus.RelayReplyReceived)
	client.pub(frame.Reply, bus.RelayReplyDone)
	await(outcomeCounts{outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeDone): 1})

	if _, err := publisher.JS().Publish(own, ownerRouteFrame(t, "INFRA", sessionID)); err != nil {
		t.Fatalf("store INFRA's frame: %v", err)
	}
	if code, text := client.closeCode(20 * time.Second); code != relaySocketCloseExpired || text != relaySocketReasonExpired {
		t.Fatalf("the socket of PRIV alone closed with %d %q, want %d %q", code, text, relaySocketCloseExpired, relaySocketReasonExpired)
	}
	client = open(registration)
	again := client.next(testwait.UntilGiveUp(t))
	if again.Op != "msg" || again.Reply == frame.Reply {
		t.Fatalf("the session's next socket sent %s, want INFRA's frame", again.raw)
	}
	client.pub(again.Reply, bus.RelayReplyReceived)
	client.pub(again.Reply, bus.RelayReplyDone)
	await(outcomeCounts{outcomeSeries(outcomeReceived): 2, outcomeSeries(outcomeDone): 2})
	await(outcomeCounts{
		outcomeSeries(outcomeNak): 0, outcomeSeries(outcomeRefused): 0, `envoy_edge_github_withheld_total{reason="project_not_held"}`: 0,
		handoverReceiptsMetric: 0, openReceiptsMetric: 0,
	})
}

// Each outcome of deliveryOutcomeValues is counted by a method of deliveryOutcomes that writes the
// outcome's line in the same call, with the delivery it counts: one case for each value, each the
// one line of that outcome its method writes, its keys besides the stamp, and the count beside it.
// A role's message names the role as its recipient; an outcome of many messages, or of none, names
// the session and the number of messages. A value with no case fails, as does a case of no value.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestEachDeliveryOutcomeWritesOneLine(t *testing.T) {
	const session, role = "ses_outcome_line", "outcome-line-role"
	message := countedDelivery{streamSeq: 41, subject: contracts.LegacyAgentSubject(session), session: session, deliveryCount: 2}
	roleMessage := message
	roleMessage.role = role
	kept := countedDelivery{streamSeq: 42, subject: "notifications.envoy.kept." + role, role: role}
	one := func(seq uint64, family, kind, recipient, outcome string, count uint64) map[string]any {
		return map[string]any{"stream_seq": float64(seq), "subject_family": family, "recipient_kind": kind, "recipient": recipient,
			"outcome": outcome, "delivery_count": float64(count)}
	}
	sessionLine := func(outcome string) map[string]any { return one(41, "agent", "session", session, outcome, 2) }
	roleLine := func(outcome string) map[string]any { return one(41, "agent", "role", role, outcome, 2) }
	cases := map[string]struct {
		count func(o *deliveryOutcomes)
		want  []map[string]any
	}{
		outcomeSent:        {func(o *deliveryOutcomes) { o.sent(message, false) }, []map[string]any{sessionLine("sent")}},
		outcomeRedelivered: {func(o *deliveryOutcomes) { o.sent(roleMessage, true) }, []map[string]any{roleLine("sent"), roleLine("redelivered")}},
		outcomeReceived: {func(o *deliveryOutcomes) {
			o.received(message, true)
			o.received(message, false)
		}, []map[string]any{sessionLine("received")}},
		outcomeDone:    {func(o *deliveryOutcomes) { o.done(roleMessage) }, []map[string]any{roleLine("done")}},
		outcomeNak:     {func(o *deliveryOutcomes) { o.nak(message) }, []map[string]any{sessionLine("nak")}},
		outcomeRefused: {func(o *deliveryOutcomes) { o.refused(message, refusalTooLarge) }, []map[string]any{sessionLine("refused")}},
		outcomeExpired: {func(o *deliveryOutcomes) {
			o.expired(session, expirySessionGone, 3)
			o.expired(session, expiryStreamRemoved, 0)
			o.keptExpired(kept)
		}, []map[string]any{
			{"messages": float64(3), "recipient_kind": "session", "recipient": session, "outcome": "expired", "reason": "session_gone"},
			{"stream_seq": float64(42), "subject_family": "envoy_kept", "recipient_kind": "role", "recipient": role, "outcome": "expired",
				"reason": "kept_hour", "delivery_count": float64(0)},
		}},
		outcomeDeadLetter: {func(o *deliveryOutcomes) { o.deadLetter(kept) }, []map[string]any{one(42, "envoy_kept", "role", role, "dead_letter", 0)}},
		outcomeGap: {func(o *deliveryOutcomes) { o.gap(session) }, []map[string]any{
			{"messages": float64(1), "recipient_kind": "session", "recipient": session, "outcome": "gap"},
		}},
	}
	for value := range cases {
		if !slices.Contains(deliveryOutcomeValues, value) {
			t.Errorf("the case %s is of no value of deliveryOutcomeValues", value)
		}
	}
	for _, value := range deliveryOutcomeValues {
		c, ok := cases[value]
		if !ok {
			t.Errorf("%s has no case", value)
			continue
		}
		t.Run(value, func(t *testing.T) {
			lines := eventlinetest.Install(t, eventline.Listener, "outcome-lines", time.Hour)
			met := metrics.New()
			outcomes := newDeliveryOutcomes(met)
			c.count(outcomes)
			var got []map[string]any
			for _, entry := range lines.Entries(t) {
				if entry["event"] != "envoy.delivery" {
					continue
				}
				for _, key := range []string{"time", "severity", "message", "event", "program", "replica", "lifetime_id", "lifetime_start", "line"} {
					delete(entry, key)
				}
				got = append(got, entry)
			}
			if fmt.Sprint(got) != fmt.Sprint(c.want) {
				t.Errorf("the %s lines are\n%v\nwant\n%v", value, got, c.want)
			}
			if counted := seriesValue(t, met, outcomeSeries(value)); counted == 0 {
				t.Errorf("%s counted nothing beside its line", value)
			}
		})
	}
}

// A reply's lines carry the delivery count of the copy the reply answers, the copy its token
// names, whichever copy the relay framed last: copy 1's received, heard from its frame still live
// once copy 2 went out, and copy 1's nak and done, heard through the token a forget kept
// (forgetFrameLocked) once copy 2 went out, each name copy 1's count.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestALateReplyToAnEarlierCopyWritesThatCopysDeliveryCount(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "late-reply-lines", time.Hour)
	rig := newFloorRig(presenceStart.Add(-time.Hour))
	relays := rig.relays
	relays.replyPrefix = "late.reply."
	relays.frames = map[string]*relayFrame{}
	const subject = "notifications.agent.ses_floor"
	sent := func(seq, delivered uint64, token string) {
		frame := &relayFrame{run: rig.run, streamID: floorStream, streamSeq: seq, subject: subject, delivered: delivered, relay: rig.run.relay, whole: &relayToken{name: token}}
		frame.whole.copied = frame.counted()
		relays.framesMu.Lock()
		relays.frameRecordedLocked(frame, bus.SessionMessage{Subject: subject, StreamSeq: seq, Delivered: delivered, StoredAt: presenceStoredAt(seq)})
		relays.frames[token] = frame
		relays.framesMu.Unlock()
		relays.framePublished(frame, true)
	}
	forget := func(token string) {
		relays.framesMu.Lock()
		defer relays.framesMu.Unlock()
		relays.forgetFrameLocked(token, relays.frames[token])
		delete(relays.frames, token)
	}
	reply := func(token, word string) {
		relays.onReply(&natsgo.Msg{Subject: relays.replyPrefix + rig.run.sessionID + "." + token, Data: []byte(word)})
	}
	sent(7, 1, "live-1")
	sent(7, 2, "live-2")
	reply("live-1", bus.RelayReplyReceived)
	sent(8, 1, "kept-1")
	forget("kept-1")
	sent(8, 2, "kept-2")
	reply("kept-1", bus.RelayReplyNak)
	reply("kept-1", bus.RelayReplyDone)

	var got []string
	for _, entry := range lines.Entries(t) {
		if entry["event"] != "envoy.delivery" || entry["outcome"] == "sent" || entry["outcome"] == "redelivered" {
			continue
		}
		got = append(got, fmt.Sprintf("%v %v at delivery %v", entry["stream_seq"], entry["outcome"], entry["delivery_count"]))
	}
	want := []string{"7 received at delivery 1", "8 nak at delivery 1", "8 received at delivery 1", "8 done at delivery 1"}
	if !slices.Equal(got, want) {
		t.Errorf("the replies to the first copies wrote %q, want %q", got, want)
	}
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestANakOfACompletedMessagesReplayNamesTheMessage(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "replay-nak-lines", time.Hour)
	rig := newFloorRig(presenceStart.Add(-time.Hour))
	relays := rig.relays
	relays.replyPrefix = "replay.nak."
	relays.logger = logging.NewWithWriter("test", io.Discard)
	relays.frames = map[string]*relayFrame{}
	const seq, subject = 9, "notifications.agent.ses_floor"
	for index, reply := range []string{bus.RelayReplyDone, bus.RelayReplyNak, bus.RelayReplyDone} {
		delivered := uint64(index + 1)
		token := fmt.Sprintf("copy-%d", delivered)
		frame := &relayFrame{run: rig.run, acker: &countingAcker{}, streamID: floorStream, streamSeq: seq, subject: subject, role: "reviewer", delivered: delivered, relay: rig.run.relay, whole: &relayToken{name: token}}
		frame.whole.copied = frame.counted()
		relays.framesMu.Lock()
		relays.frameRecordedLocked(frame, bus.SessionMessage{Subject: subject, StreamSeq: seq, Delivered: delivered, StoredAt: presenceStoredAt(seq)})
		relays.frames[token] = frame
		relays.framesMu.Unlock()
		relays.framePublished(frame, true)
		relays.onReply(&natsgo.Msg{Subject: relays.replyPrefix + rig.run.sessionID + "." + token, Data: []byte(reply)})
	}

	var got []string
	for _, entry := range lines.Entries(t) {
		if entry["event"] == "envoy.delivery" && entry["outcome"] != "sent" && entry["outcome"] != "redelivered" {
			got = append(got, fmt.Sprintf("%v of %v %v at delivery %v for %v %v", entry["outcome"], entry["subject_family"], entry["stream_seq"],
				entry["delivery_count"], entry["recipient_kind"], entry["recipient"]))
		}
	}
	want := []string{"received of agent 9 at delivery 1 for role reviewer", "done of agent 9 at delivery 1 for role reviewer",
		"nak of agent 9 at delivery 2 for role reviewer"}
	if !slices.Equal(got, want) {
		t.Errorf("the replies to a message's first copy and to its replays wrote %q, want %q", got, want)
	}
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestACopyRefusedByItsSubjectIsTheSessionsOutcome(t *testing.T) {
	const sessionID = "ses_outcome_subject_line"
	for _, row := range []struct{ name, subject, reason string }{
		{"another session's form", formSubject(t, "INFRA", "ses_outcome_subject_line_other"), withheldAnotherSessionForm},
		{"the session's list", native.SessionListPrefix + sessionID, withheldSessionList},
	} {
		t.Run(row.name, func(t *testing.T) {
			lines := eventlinetest.Install(t, eventline.Listener, "refused-by-subject", time.Hour)
			rig := startOutcomeRig(t)
			startSessionStandIn(t, rig.url, sessionID, answerDone)
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", "notifications.dispatch.>"))
			if row.reason == withheldSessionList {
				addStreamSubject(t, rig.harness.client.JS(), native.SessionListPrefix+">")
				rig.awaitStarted(t, sessionID)
				filterOnLists(t, rig.sessionConsumerRig, sessionID, row.subject)
			}
			item := listenerTestEnvelope(contracts.RoleSubject("INFRA", "reviewer"), "refused-by-subject-"+id.New())
			if _, err := rig.harness.client.JS().Publish(row.subject, marshalListenerEnvelope(t, item)); err != nil {
				t.Fatalf("store the role message on %s: %v", row.subject, err)
			}
			awaitCounts(t, rig.met, outcomeCounts{refusalSeries(row.reason): 1})
			var got []string
			for _, entry := range lines.Entries(t) {
				if entry["event"] == "envoy.delivery" {
					got = append(got, fmt.Sprintf("%v for %v %v", entry["outcome"], entry["recipient_kind"], entry["recipient"]))
				}
			}
			if want := []string{"refused for session " + sessionID}; !slices.Equal(got, want) {
				t.Errorf("the refused copy wrote %q, want %q", got, want)
			}
		})
	}
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAProgramsMessageThatNamesARoleIsTheFollowersOutcome(t *testing.T) {
	const subject, role = native.ProgramTopicPrefix + "deploys", "program-outcome-reviewer"
	for _, row := range []struct {
		name, topic, mark string
		counts            outcomeCounts
		outcomes          []string
	}{
		{"a_role_field_under_its_own_topic", subject, role, outcomeCounts{refusalSeries(copyrules.ForgedTopic): 1}, []string{"refused"}},
		{"a_roles_topic", contracts.RoleTopicPrefix + role, "", outcomeCounts{refusalSeries(copyrules.ForgedTopic): 1}, []string{"refused"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			lines := eventlinetest.Install(t, eventline.Listener, "a-programs-message", time.Hour)
			rig := startOutcomeRig(t)
			const follower = "ses_program_outcome_follower"
			startSessionStandIn(t, rig.url, follower, answerDone)
			rig.subscribe(t, consumerRegistration(follower, "epoch-1", native.ProgramTopicPrefix+">"))
			rig.awaitStarted(t, follower)
			item := listenerTestEnvelope(row.topic, "program-outcome-"+id.New())
			item.Source, item.Role = "program", row.mark
			if _, err := rig.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item)); err != nil {
				t.Fatalf("store the program's message: %v", err)
			}
			awaitCounts(t, rig.met, row.counts)
			var got, want []string
			for _, entry := range lines.Entries(t) {
				if entry["event"] == "envoy.delivery" {
					got = append(got, fmt.Sprintf("%v for %v %v", entry["outcome"], entry["recipient_kind"], entry["recipient"]))
				}
			}
			for _, outcome := range row.outcomes {
				want = append(want, outcome+" for session "+follower)
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("a program's message that names topic %q and role %q wrote %q, want %q", row.topic, row.mark, got, want)
			}
		})
	}
}
