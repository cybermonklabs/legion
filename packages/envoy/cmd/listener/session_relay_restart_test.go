package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

var errCreateFault = errors.New("create fault injected by the test")

func failCreates(t *testing.T, rig *relayRig, sessionID string, n int) <-chan struct{} {
	t.Helper()
	name, _ := bus.SessionConsumerName(sessionID)
	failed := make(chan struct{}, n)
	var mu sync.Mutex
	left := n
	consumers := rig.deps.consumers.consumers
	consumers.SetCreateFault(func(consumer string) error {
		mu.Lock()
		defer mu.Unlock()
		if consumer != name || left == 0 {
			return nil
		}
		left--
		failed <- struct{}{}
		return errCreateFault
	})
	t.Cleanup(func() { consumers.SetCreateFault(nil) })
	leavePullRequest(t, rig, sessionID)
	return failed
}

func leavePullRequest(t *testing.T, rig *relayRig, sessionID string) {
	t.Helper()
	conn := testnats.Connect(t, rig.url)
	t.Cleanup(conn.Close)
	before, err := rig.consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s before a pull request is left on it: %v", sessionID, err)
	}
	leavePullWaiting(t, conn, sessionID)
	testwait.Until(t, fmt.Sprintf("the pull request left at the server to wait beside the %d before it", before.NumWaiting), func() (string, bool) {
		info, err := rig.consumers.Info(testwait.Context(t), sessionID)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d waiting", info.NumWaiting), info.NumWaiting > before.NumWaiting
	})
}

func awaitCreateFailure(t *testing.T, failed <-chan struct{}) {
	t.Helper()
	testwait.Receive(t, "the relay's restart to reach its create", failed)
}

func TestARelayListedWhileItsOwnRequestWaitedDoesNotRestartFromTheList(t *testing.T) {
	t.Parallel()
	rig, fake := newRelayRigUnownedOnFakeClock(t)
	const sessionID = "ses_listed_beside_request"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	leavePullRequest(t, rig, sessionID)
	asked, listedAt := fake.Now(), rig.deps.consumers.mark()
	listed, whole := rig.relays.listConsumers()
	if !whole || listed[sessionID] == nil {
		t.Fatalf("the relays' list of the session consumers is whole %t and holds the session's %t, want both", whole, listed[sessionID] != nil)
	}
	_, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	awaitAckState(t, rig.consumers, sessionID, 1, 0)
	fake.Set(asked.Add(2 * time.Second))
	_, pull, outcome := rig.relays.restart(testwait.Context(t), &relayRun{
		sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1),
		listed: listed[sessionID], listedAt: listedAt, listAsked: asked, requestLeft: asked.Add(time.Second),
	})
	if pull == nil {
		t.Fatalf("the restart pulled nothing, outcome %v", outcome)
	}
	t.Cleanup(pull.Stop)
	within, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
	defer cancel()
	msg, err := pull.Next(within)
	if err != nil {
		t.Fatalf("the message that the left request took after the list did not come again: %v", err)
	}
	if msg.StreamSeq != seq {
		t.Fatalf("the restarted pull got stream sequence %d, want %d", msg.StreamSeq, seq)
	}
}

const relayFoundNoConsumer = "session relay found no consumer for the session; it looks again before it pauses"

const relayPausedWithNoConsumer = "session relay paused: the session has no consumer; its next registration creates one"

var missingConsumerLooks = []time.Duration{time.Second, 3 * time.Second, 7 * time.Second, 15 * time.Second, relayMissingBound}

func outlastMissingConsumer(t *testing.T, fake *clocktest.Fake, missed time.Time) {
	t.Helper()
	for index := range missingConsumerLooks {
		lookForConsumer(t, fake, missed, index)
	}
}

func lookForConsumer(t *testing.T, fake *clocktest.Fake, missed time.Time, index int) {
	t.Helper()
	at := missed.Add(missingConsumerLooks[index])
	fake.AwaitArmedAt(t, fmt.Sprintf("the relay's look %d for its session's missing consumer", index+1), at)
	fake.Set(at)
}

type missingConsumer struct {
	*relayRig
	fake      *clocktest.Fake
	met       *metrics.Registry
	sessionID string
	agent     string
	standIn   *sessionStandIn
	floor     uint64
	finds     int
	missed    time.Time
	stored    []contracts.Envelope
}

func startMissingConsumer(t *testing.T, configure ...func(*sessionRelays)) *missingConsumer {
	t.Helper()
	m := startConsumerToMiss(t, configure...)
	m.lose(t, relayRetryFirst)
	return m
}

func startConsumerToMiss(t *testing.T, configure ...func(*sessionRelays)) *missingConsumer {
	t.Helper()
	met := metrics.New()
	rig, fake := newRelayRigOnFakeClock(t, append(configure, func(relays *sessionRelays) {
		relays.delivery.consumerCounts = newSessionConsumerCounts(met)
	})...)
	m := &missingConsumer{relayRig: rig, fake: fake, met: met, sessionID: "ses_missing_consumer_" + id.New()}
	m.agent = contracts.LegacyAgentSubject(m.sessionID)
	m.standIn = startSessionStandIn(t, rig.url, m.sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(m.sessionID, "epoch-1"))
	return m
}

func (m *missingConsumer) lose(t *testing.T, retry time.Duration) {
	t.Helper()
	m.settle(t)
	m.removeConsumer(t, retry)
	m.stored = nil
	for range 2 {
		item, _ := m.storeEvent(t, m.agent)
		m.stored = append(m.stored, item)
	}
}

func (m *missingConsumer) settle(t *testing.T) {
	t.Helper()
	m.floor = m.noneThroughMarker(t, m.standIn, m.sessionID).seq
	awaitAcked(t, m.consumers, m.sessionID, m.floor)
}

func (m *missingConsumer) removeConsumer(t *testing.T, retry time.Duration) {
	t.Helper()
	m.finds++
	awaitSessionConsumerStored(t, m.harness.client.Conn, m.sessionID)
	if err := m.harness.client.JS().DeleteConsumer(bus.Stream, fixedConsumerName(t, m.sessionID)); err != nil {
		t.Fatalf("delete the consumer of %s under its pull: %v", m.sessionID, err)
	}
	awaitLines(t, m.relayRig, "session relay pull ended; restarting at the ack floor", m.sessionID, m.finds)
	m.missed = m.fake.Now().Add(retry)
	m.fake.AwaitArmedAt(t, "the relay's retry after its pull ended", m.missed)
	m.fake.Set(m.missed)
	awaitCounts(t, m.met, outcomeCounts{consumerMissingMetric: float64(m.finds), sessionsWithoutConsumerMetric: 1})
}

func (m *missingConsumer) comeBackAtLook(t *testing.T, index int) {
	t.Helper()
	m.fake.Set(m.comeBackBeforeLook(t, index))
}

func (m *missingConsumer) comeBackBeforeLook(t *testing.T, index int) time.Time {
	t.Helper()
	at := m.missed.Add(missingConsumerLooks[index])
	m.fake.AwaitArmedAt(t, "the relay's look after its consumer comes back", at)
	if _, err := m.consumers.Ensure(testwait.Context(t), m.sessionID, []string{m.agent}, m.floor+1); err != nil {
		t.Fatalf("make the consumer of %s again as another listener does: %v", m.sessionID, err)
	}
	return at
}

func (m *missingConsumer) requireRelayed(t *testing.T) {
	t.Helper()
	requireFrames(t, m.standIn.receive(t, len(m.stored)), m.stored...)
	m.noneThroughMarker(t, m.standIn, m.sessionID)
	requireCounts(t, m.met, outcomeCounts{consumerMissingMetric: float64(m.finds), sessionsWithoutConsumerMetric: 0})
	awaitPulled(t, m.consumers, []string{m.sessionID})
	if info, err := m.consumers.Info(testwait.Context(t), m.sessionID); err != nil || info.NumWaiting != 1 {
		t.Fatalf("the consumer of %s = %+v, %v; want the one pull of one relay waiting on it", m.sessionID, info, err)
	}
}

func (m *missingConsumer) requirePauses(t *testing.T, want int) {
	t.Helper()
	if lines := linesIn(m.harness.logs.String(), relayPausedWithNoConsumer, map[string]any{"session_id": m.sessionID}); len(lines) != want {
		t.Fatalf("the relay of %s logged its pause with no consumer %d times, want %d: %v", m.sessionID, len(lines), want, lines)
	}
}

func (m *missingConsumer) registerAgain(t *testing.T) {
	t.Helper()
	m.subscribe(t, fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[],"delivery":{"consumer":true,"epoch":"epoch-1","resume":{"stream_id":%q,"seq":%d}}}`,
		m.sessionID, m.streamID(t), m.floor))
}

func (m *missingConsumer) awaitRelayEnded(t *testing.T) {
	t.Helper()
	if !m.relays.runs.wait(testwait.Context(t)) {
		t.Fatalf("the relay of %s still waits for its consumer", m.sessionID)
	}
}

func TestARelayGoesOnWithAConsumerThatComesBackBetweenItsLooks(t *testing.T) {
	for _, missedLooks := range []int{0, 3} {
		t.Run(fmt.Sprintf("after %d more looks without it", missedLooks), func(t *testing.T) {
			t.Parallel()
			m := startMissingConsumer(t)
			for index := range missedLooks {
				lookForConsumer(t, m.fake, m.missed, index)
			}
			m.comeBackAtLook(t, missedLooks)
			m.requireRelayed(t)
			m.requirePauses(t, 0)
		})
	}
}

func TestARelayThatFoundItsConsumerAgainLooksForTheWholeBoundAtTheNextLoss(t *testing.T) {
	t.Parallel()
	m := startMissingConsumer(t)
	for index := range len(missingConsumerLooks) - 2 {
		lookForConsumer(t, m.fake, m.missed, index)
	}
	m.comeBackAtLook(t, len(missingConsumerLooks)-2)
	m.requireRelayed(t)
	m.lose(t, 2*relayRetryFirst)
	for index := range len(missingConsumerLooks) - 1 {
		lookForConsumer(t, m.fake, m.missed, index)
	}
	m.comeBackAtLook(t, len(missingConsumerLooks)-1)
	m.requireRelayed(t)
	m.requirePauses(t, 0)
}

func TestALateAnswerToAFrameOfAMissingConsumerSettlesNothingOnTheConsumerMadeAgain(t *testing.T) {
	t.Parallel()
	m := startConsumerToMiss(t)
	m.settle(t)
	m.standIn.silent.Store(true)
	held, seq := m.storeEvent(t, m.agent)
	frame := m.standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, held)
	m.standIn.silent.Store(false)
	awaitAckState(t, m.consumers, m.sessionID, 1, m.floor)
	m.removeConsumer(t, relayRetryFirst)
	next := m.comeBackBeforeLook(t, 0)

	ctx := testwait.Context(t)
	pull, err := m.consumers.Pull(ctx, m.sessionID, fixedConsumerName(t, m.sessionID), nil)
	if err != nil {
		t.Fatalf("pull the consumer made again for %s as another listener does: %v", m.sessionID, err)
	}
	t.Cleanup(pull.Stop)
	if msg, err := pull.Next(ctx); err != nil || msg.StreamSeq != seq {
		t.Fatalf("the consumer made again gave sequence %d, %v; want %d, the message the session holds unanswered", msg.StreamSeq, err, seq)
	}
	awaitAckState(t, m.consumers, m.sessionID, 1, m.floor)
	m.standIn.reply(frame, bus.RelayReplyDone)
	m.relays.readReplies(ctx)
	if testwait.Holds(500*time.Millisecond, testwait.Poll, func() bool {
		info, err := m.relays.delivery.consumers.Info(ctx, m.sessionID)
		if err != nil {
			t.Fatalf("read the consumer made again for %s: %v", m.sessionID, err)
		}
		return info.NumAckPending != 1
	}) {
		t.Fatalf("a done for the frame of the consumer that went missing settled sequence %d on the consumer made again", seq)
	}
	pull.Stop()
	m.fake.Set(next)
	requireFrames(t, m.standIn.receive(t, 1), held)
	m.noneThroughMarker(t, m.standIn, m.sessionID)
}

func TestARelayTakesAConsumerThatComesBackFromThePullThatWaitsOnIt(t *testing.T) {
	t.Parallel()
	m := startConsumerToMiss(t)
	m.settle(t)
	m.removeConsumer(t, relayRetryFirst)
	next := m.comeBackBeforeLook(t, 0)
	other := openNextOwnerPull(t, m.consumers, m.sessionID)
	t.Cleanup(other.Stop)
	m.fake.Set(next)
	if msg, err := other.Next(testwait.Context(t)); err == nil {
		t.Fatalf("another listener's pull got sequence %d after the relay found its consumer, want the pull ended", msg.StreamSeq)
	}
	m.noneThroughMarker(t, m.standIn, m.sessionID)
}

func TestARelayPausesOnceItsConsumerStayedMissingForTheBound(t *testing.T) {
	t.Parallel()
	m := startMissingConsumer(t)
	outlastMissingConsumer(t, m.fake, m.missed)
	m.awaitRelayEnded(t)
	m.requirePauses(t, 1)
	requireCounts(t, m.met, outcomeCounts{consumerMissingMetric: 1, sessionsWithoutConsumerMetric: 1})
	m.requireNoConsumer(t, m.sessionID)
	m.registerAgain(t)
	m.requireRelayed(t)
}

func TestARegistrationWakesARelayThatLooksForItsConsumer(t *testing.T) {
	t.Parallel()
	m := startMissingConsumer(t)
	m.fake.AwaitArmedAt(t, "the relay's first look for its missing consumer", m.missed.Add(missingConsumerLooks[0]))
	m.registerAgain(t)
	m.requireRelayed(t)
	m.requirePauses(t, 0)
}

func TestAConsumerMadeAndLostAgainBeforeTheNextLookIsANewLoss(t *testing.T) {
	t.Parallel()
	var gate *loopGate
	m := startMissingConsumer(t, func(relays *sessionRelays) { gate = newLoopGate(t, relays) })
	for index := range 3 {
		lookForConsumer(t, m.fake, m.missed, index)
	}
	m.fake.AwaitArmedAt(t, "the relay's fourth look for its missing consumer", m.missed.Add(missingConsumerLooks[3]))
	gate.holdLoop(t, m.relays)
	m.registerAgain(t)
	awaitCounts(t, m.met, outcomeCounts{consumerMissingMetric: 1, sessionsWithoutConsumerMetric: 0})
	awaitSessionConsumerStored(t, m.harness.client.Conn, m.sessionID)
	if err := m.harness.client.JS().DeleteConsumer(bus.Stream, fixedConsumerName(t, m.sessionID)); err != nil {
		t.Fatalf("delete the consumer the registration made for %s: %v", m.sessionID, err)
	}
	gate.release()
	awaitCounts(t, m.met, outcomeCounts{consumerMissingMetric: 2, sessionsWithoutConsumerMetric: 1})
	outlastMissingConsumer(t, m.fake, m.fake.Now())
	m.awaitRelayEnded(t)
	m.requirePauses(t, 1)
	requireCounts(t, m.met, outcomeCounts{consumerMissingMetric: 2, sessionsWithoutConsumerMetric: 1})
}

func TestARelayThatLooksForItsConsumerEndsAtOnce(t *testing.T) {
	for name, end := range map[string]func(*testing.T, *missingConsumer){
		"when its session deregisters": func(t *testing.T, m *missingConsumer) { m.deregister(t, m.sessionID, "") },
		"when its receive term ends":   func(_ *testing.T, m *missingConsumer) { m.relays.clearOwned(nil) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := startMissingConsumer(t)
			m.fake.AwaitArmedAt(t, "the relay's first look for its missing consumer", m.missed.Add(missingConsumerLooks[0]))
			end(t, m)
			m.awaitRelayEnded(t)
			m.fake.Set(m.missed.Add(relayMissingBound))
			m.requireNoConsumer(t, m.sessionID)
			m.requirePauses(t, 0)
			awaitCounts(t, m.met, outcomeCounts{consumerMissingMetric: 1, sessionsWithoutConsumerMetric: 0})
		})
	}
}

func TestARelayThatLooksForItsConsumerHoldsNoRestartTurn(t *testing.T) {
	t.Parallel()
	m := startMissingConsumer(t, func(relays *sessionRelays) { relays.restarts = make(chan struct{}, 1) })
	m.fake.AwaitArmedAt(t, "the relay's first look for its missing consumer", m.missed.Add(missingConsumerLooks[0]))
	other := "ses_missing_consumer_other_" + id.New()
	standIn := startSessionStandIn(t, m.url, other, answerDone)
	m.subscribe(t, consumerRegistration(other, "epoch-1"))
	item, _ := m.storeEvent(t, contracts.LegacyAgentSubject(other))
	requireFrames(t, standIn.receive(t, 1), item)
}

func TestARelayThatFindsItsConsumerGoneCountsTheSessionWhileItsCreateFromAMarkFails(t *testing.T) {
	t.Parallel()
	for _, fails := range []int{0, 2} {
		t.Run(fmt.Sprintf("the create fails %d times", fails), func(t *testing.T) {
			t.Parallel()
			m := startConsumerToMiss(t)
			m.settle(t)
			failed := failCreates(t, m.relayRig, m.sessionID, fails)
			mark := mustJSON(t, bus.SessionResumeRecord{Floor: m.floor, StreamID: m.streamID(t), Restart: "the mark of a cut restart"})
			if _, err := m.harness.client.JS().Publish(bus.SessionResumeSubject(m.sessionID), mark); err != nil {
				t.Fatalf("store the mark of a restart that another listener cut before its create: %v", err)
			}
			m.finds++
			awaitSessionConsumerStored(t, m.harness.client.Conn, m.sessionID)
			if err := m.harness.client.JS().DeleteConsumer(bus.Stream, fixedConsumerName(t, m.sessionID)); err != nil {
				t.Fatalf("delete the consumer of %s under its pull, as the cut restart did: %v", m.sessionID, err)
			}
			awaitLines(t, m.relayRig, "session relay pull ended; restarting at the ack floor", m.sessionID, 1)
			at := m.fake.Now().Add(relayRetryFirst)
			m.stored = nil
			for range 2 {
				item, _ := m.storeEvent(t, m.agent)
				m.stored = append(m.stored, item)
			}
			m.fake.AwaitArmedAt(t, "the relay's retry after its pull ended", at)
			m.fake.Set(at)
			retry := 2 * relayRetryFirst
			for range fails {
				awaitCreateFailure(t, failed)
				awaitCounts(t, m.met, outcomeCounts{consumerMissingMetric: 1, sessionsWithoutConsumerMetric: 1})
				at = at.Add(retry)
				m.fake.AwaitArmedAt(t, "the relay's retry after its create from the mark failed", at)
				m.fake.Set(at)
				retry *= 2
			}
			m.requireRelayed(t)
		})
	}
}

func TestARelayThatFindsItsConsumerGoneAgainFromAMarkLooksForItForTheWholeBoundOfThatLoss(t *testing.T) {
	t.Parallel()
	var gate *loopGate
	m := startMissingConsumer(t, func(relays *sessionRelays) { gate = newLoopGate(t, relays) })
	for index := range 3 {
		lookForConsumer(t, m.fake, m.missed, index)
	}
	m.fake.AwaitArmedAt(t, "the relay's fourth look for its missing consumer", m.missed.Add(missingConsumerLooks[3]))
	gate.holdLoop(t, m.relays)
	m.registerAgain(t)
	awaitCounts(t, m.met, outcomeCounts{consumerMissingMetric: 1, sessionsWithoutConsumerMetric: 0})
	awaitSessionConsumerStored(t, m.harness.client.Conn, m.sessionID)
	failed := failCreates(t, m.relayRig, m.sessionID, 1)
	record := func(restart string) {
		t.Helper()
		if _, err := m.harness.client.JS().Publish(bus.SessionResumeSubject(m.sessionID), mustJSON(t, bus.SessionResumeRecord{Floor: m.floor, StreamID: m.streamID(t), Restart: restart})); err != nil {
			t.Fatalf("store the resume record of %s: %v", m.sessionID, err)
		}
	}
	record("the mark of a restart that another listener cut before its create")
	if err := m.harness.client.JS().DeleteConsumer(bus.Stream, fixedConsumerName(t, m.sessionID)); err != nil {
		t.Fatalf("delete the consumer the registration made for %s, as the cut restart did: %v", m.sessionID, err)
	}
	found := m.fake.Now()
	gate.release()
	awaitCreateFailure(t, failed)
	retry := found.Add(2 * relayRetryFirst)
	m.fake.AwaitArmedAt(t, "the relay's retry after its create from the mark failed", retry)
	requireCounts(t, m.met, outcomeCounts{consumerMissingMetric: 2, sessionsWithoutConsumerMetric: 1})
	record("")
	m.fake.Set(retry)
	for _, look := range []time.Duration{4 * relayRetryFirst, 8 * relayRetryFirst, 16 * relayRetryFirst, relayMissingBound} {
		at := found.Add(look)
		m.fake.AwaitArmedAt(t, fmt.Sprintf("the relay's look %s after the restart that found the consumer gone again", look), at)
		m.fake.Set(at)
	}
	m.awaitRelayEnded(t)
	m.requirePauses(t, 1)
}

func TestARestartThatMakesTheConsumerItFoundGoneCountsTheSessionWithOneWhileItsFilterIsHeld(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	rig := newRelayRigUnownedOn(t, relayRigClient(t, url), url, relayPauseFirst, relayPauseMax)
	met := metrics.New()
	rig.relays.delivery.consumerCounts = newSessionConsumerCounts(met)
	sessionID := "ses_found_gone_filter_held_" + id.New()
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	ctx := testwait.Context(t)
	streamID, err := rig.consumers.StreamID(ctx)
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	if _, err := rig.harness.client.JS().Publish(bus.SessionResumeSubject(sessionID), mustJSON(t, bus.SessionResumeRecord{StreamID: streamID, Restart: "the mark of a cut restart"})); err != nil {
		t.Fatalf("store the mark of a restart that another listener cut before its create: %v", err)
	}
	if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, fixedConsumerName(t, sessionID)); err != nil {
		t.Fatalf("delete the consumer of %s, as the cut restart did: %v", sessionID, err)
	}
	var once sync.Once
	rig.deps.consumers.consumers.SetInfoFault(func(string) error {
		once.Do(func() {
			if err := interestBucket(t, rig.sessionConsumerRig).Delete(sessionID); err != nil {
				t.Errorf("lose %s's interest row under the restart: %v", sessionID, err)
			}
		})
		return nil
	})
	t.Cleanup(func() { rig.deps.consumers.consumers.SetInfoFault(nil) })
	_, pull, outcome := rig.relays.restart(ctx, &relayRun{sessionID: sessionID, resume: make(chan uint64, 1)})
	if pull != nil || outcome != relayRetry {
		t.Fatalf("control: the restart = pull %v, outcome %v; want no pull and a retry, its filter held for the missing interest row", pull, outcome)
	}
	if _, err := rig.consumers.Info(ctx, sessionID); err != nil {
		t.Fatalf("control: the consumer the restart made from the mark: %v", err)
	}
	requireCounts(t, met, outcomeCounts{consumerMissingMetric: 1, sessionsWithoutConsumerMetric: 0})
}

func requireNoConsumer(t *testing.T, consumers *bus.SessionConsumers, sessionID string) {
	t.Helper()
	if info, err := consumers.Info(context.Background(), sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Fatalf("the consumer of %s after its restart's create failed: %+v, %v; want it deleted", sessionID, info, err)
	}
}

func sessionWithAHeldFrame(t *testing.T, prefix string) (*relayRig, *clocktest.Fake, string, *sessionStandIn, contracts.Envelope, uint64) {
	t.Helper()
	rig, fake := newRelayRigOnFakeClock(t)
	sessionID, standIn, held, floor := sessionWithAHeldFrameOn(t, rig, prefix)
	return rig, fake, sessionID, standIn, held, floor
}

func sessionWithAHeldFrameOn(t *testing.T, rig *relayRig, prefix string) (string, *sessionStandIn, contracts.Envelope, uint64) {
	t.Helper()
	sessionID := prefix + id.New()
	agent := contracts.LegacyAgentSubject(sessionID)
	var holdNext atomic.Bool
	standIn := startSessionStandIn(t, rig.url, sessionID, func(frame relayedFrame) []string {
		if holdNext.CompareAndSwap(true, false) {
			return []string{bus.RelayReplyReceived}
		}
		return answerDone(frame)
	})
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	written, floor := rig.storeEvent(t, agent)
	requireFrames(t, standIn.receive(t, 1), written)
	awaitAcked(t, rig.consumers, sessionID, floor)
	holdNext.Store(true)
	held, _ := rig.storeEvent(t, agent)
	requireFrames(t, standIn.receive(t, 1), held)
	awaitAckState(t, rig.consumers, sessionID, 1, floor)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	return sessionID, standIn, held, floor
}

func TestAListenersStopDuringARelaysRestartSkipsNoMessage(t *testing.T) {
	t.Parallel()
	ending := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	sessionID := "ses_relay_stopped_" + id.New()
	topic := "notifications.github.o." + id.New() + ".push"
	standIn := startSessionStandIn(t, ending.url, sessionID, answerDone)
	ending.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
	unseen, unseenSeq := ending.storeEvent(t, topic)
	pullAsAnEndedListener(t, ending, sessionID, unseenSeq)
	awaitSessionConsumerStored(t, ending.harness.client.Conn, sessionID)
	leavePullRequest(t, ending, sessionID)

	stopped, ctx := make(chan struct{}), testwait.Context(t)
	stop := sync.OnceFunc(func() {
		go func() {
			defer close(stopped)
			ending.relays.stop(ctx)
		}()
		<-ending.relays.ctx.Done()
	})
	ending.deps.consumers.consumers.SetDeleteAnswerFault(func(string) error {
		stop()
		return nil
	})
	ending.relays.setOwned(endlessTerm())
	testwait.Receive(t, "the listener's stop to end its relays", stopped)
	requireNoConsumer(t, ending.consumers, sessionID)

	next := newRelayRigUnownedOn(t, relayRigClient(t, ending.url), ending.url, relayPauseFirst, relayPauseMax)
	next.relays.setOwned(endlessTerm())
	next.subscribe(t, consumerRegistration(sessionID, "epoch-2", topic))
	later, _ := next.storeEvent(t, topic)
	requireFrames(t, standIn.receive(t, 1), unseen)
	requireFrames(t, standIn.receive(t, 1), later)
}

const relayRestartCutOff = "session relay restart cut off: this pod's receive term ended, or another pod may hold the machine's lease, before the restart was over; a call it had already sent can still land, and it tries again after its retry wait while the session is still this listener's"

func finishAsAnEndedListener(t *testing.T, rig *relayRig, sessionID string, seq uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	info, err := rig.consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	ended, err := rig.consumers.Pull(ctx, sessionID, info.Name, nil)
	if err != nil {
		t.Fatalf("pull as the listener that ends: %v", err)
	}
	defer ended.Stop()
	msg, err := ended.Next(ctx)
	if err != nil || msg.StreamSeq != seq {
		t.Fatalf("the ending listener pulled %d, %v; want %d", msg.StreamSeq, err, seq)
	}
	if err := msg.Ack(); err != nil {
		t.Fatalf("ack %d as the session's answer through the listener that ends: %v", seq, err)
	}
}

// A relay restart cut between its resume record and its create, at the old pod's loss deadline or
// by the end of its term, leaves the session with no consumer and that record. The pod that holds
// the lease next never served the session and holds no start of its own. Its relay makes the
// consumer from the record at once (bus.SessionConsumers.RestartAtFloor), so, with no
// registration, the session gets each message once and in stream order, within the core's 15 s of
// the take-over or of the message's sending, whichever is later, and no message it had finished.
// A relay that waits for the session's next registration instead looks for the consumer for 30 s
// (relayMissingBound) and then pauses until the heartbeat, up to 90 s later. The control's restart
// is not cut.
func TestARelayRestartCutBeforeItsCreateIsFinishedByTheNextHolderWithinTheBound(t *testing.T) {
	t.Parallel()
	const bound = 15 * time.Second
	for _, row := range []struct {
		name string
		cut  string
	}{
		{name: "control: the restart is not cut"},
		{name: "cut at the old pod's loss deadline", cut: "deadline"},
		{name: "cut by the end of the old pod's term", cut: "term"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			old := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			sessionID := "ses_cut_restart_" + id.New()
			agent := contracts.LegacyAgentSubject(sessionID)
			standIn := startSessionStandIn(t, old.url, sessionID, answerDone)
			old.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			awaitSessionConsumerStored(t, old.harness.client.Conn, sessionID)
			_, finishedSeq := old.storeEvent(t, agent)
			finishAsAnEndedListener(t, old, sessionID, finishedSeq)
			awaitAcked(t, old.consumers, sessionID, finishedSeq)
			held, heldSeq := old.storeEvent(t, agent)
			pullAsAnEndedListener(t, old, sessionID, heldSeq)
			awaitAckState(t, old.consumers, sessionID, 1, finishedSeq)
			leavePullRequest(t, old, sessionID)

			clock := newFakeLeaseClock()
			lease := testLease(leaseBucket(t), "pod-a", productionLeaseConfig(), clock.now)
			lease.step()
			status := lease.Status()
			if !status.Holding {
				t.Fatalf("RIG: pod-a did not take the lease: %+v", status)
			}
			const left = 2 * time.Second
			clock.advance(leaseTTL - leaseMargin - left)
			termCtx, endTerm := context.WithCancel(context.Background())
			defer endTerm()
			var checked atomic.Int64
			old.deps.consumers.afterStoredRowRead = func() { checked.Store(time.Now().UnixNano()) }
			reached := make(chan struct{})
			var once sync.Once
			old.deps.consumers.consumers.SetCreateFault(func(string) error {
				once.Do(func() {
					defer close(reached)
					switch row.cut {
					case "deadline":
						clock.advance(left)
						time.Sleep(time.Until(time.Unix(0, checked.Load()).Add(left + 200*time.Millisecond)))
					case "term":
						endTerm()
						time.Sleep(200 * time.Millisecond)
					}
				})
				return nil
			})
			old.relays.setOwned(&relayTerm{ctx: termCtx, untilLoss: func() time.Duration { return lease.UntilLoss(status.Term) }})
			testwait.Receive(t, "RIG: the old pod's restart to write its record, delete the consumer and reach its create", reached)
			want := []contracts.Envelope{held}
			if row.cut == "" {
				requireFrames(t, standIn.receive(t, 1), held)
				awaitAcked(t, old.consumers, sessionID, heldSeq)
				want = nil
			} else {
				awaitLines(t, old, relayRestartCutOff, sessionID, 1)
				requireNoConsumer(t, old.consumers, sessionID)
			}
			old.relays.clearOwned(nil)
			endTerm()
			if !old.relays.runs.wait(testwait.Context(t)) {
				t.Fatal("RIG: the old pod's relay did not end with its term")
			}

			next := newRelayRigUnownedOn(t, relayRigClient(t, old.url), old.url, relayPauseFirst, relayPauseMax)
			waitFor(t, "RIG: the next holder to read the session's entry", func() bool {
				_, err := next.harness.sessions.Get(sessionID)
				return err == nil
			})
			tookOver := time.Now()
			next.relays.setOwned(endlessTerm())
			sent := map[string]time.Time{held.EventID: tookOver}
			for range 3 {
				item, _ := next.storeEvent(t, agent)
				want = append(want, item)
				sent[item.EventID] = time.Now()
			}
			var frames []relayedFrame
			for end := time.After(bound); len(frames) < len(want); {
				select {
				case frame := <-standIn.frames:
					frames = append(frames, frame)
					continue
				case <-end:
				}
				break
			}
			if len(frames) < len(want) {
				_, err := next.consumers.Info(testwait.Context(t), sessionID)
				t.Fatalf("PRODUCT: the session received %v, %d of the %d messages it is owed, within %s of the take-over and with no registration; its consumer reads %v", frameEvents(frames), len(frames), len(want), bound, err)
			}
			requireFrames(t, frames, want...)
			relayer := strings.TrimSuffix(next.relays.replyPrefix, ".")
			for _, frame := range frames {
				if late := frame.arrived.Sub(sent[frame.item.EventID]); late > bound {
					t.Errorf("PRODUCT: seq %d reached the session %s after the take-over or its sending, want within %s", frame.seq, late, bound)
				}
				if got := frame.listener(); got != relayer {
					t.Errorf("seq %d was relayed by %s, want the next holder %s", frame.seq, got, relayer)
				}
			}
			t.Logf("FACT: the next holder relayed the first message %s after the take-over", frames[0].arrived.Sub(tookOver))
			standIn.none(t, time.Second)
		})
	}
}

func TestSessionConsumerRestartWhoseCreateFailsRecreatesTheConsumerAtTheFloor(t *testing.T) {
	t.Parallel()
	rig, fake, sessionID, standIn, held, floor := sessionWithAHeldFrame(t, "ses_create_failed_")
	agent := contracts.LegacyAgentSubject(sessionID)

	failed := failCreates(t, rig, sessionID, 2)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	awaitCreateFailure(t, failed)
	requireNoConsumer(t, rig.consumers, sessionID)
	missed := []contracts.Envelope{held}
	for range 3 {
		item, _ := rig.storeEvent(t, agent)
		missed = append(missed, item)
	}
	first := fake.Now().Add(relayRetryFirst)
	fake.AwaitArmedAt(t, "the relay's first retry after the failed create", first)
	fake.Set(first)
	awaitCreateFailure(t, failed)
	requireNoConsumer(t, rig.consumers, sessionID)
	second := first.Add(2 * relayRetryFirst)
	fake.AwaitArmedAt(t, "the relay's second retry after the failed create", second)
	fake.Set(second)

	requireFrames(t, standIn.receive(t, len(missed)), missed...)
	rig.noneThroughMarker(t, standIn, sessionID)
	info, err := rig.consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer the relay created again: %v", err)
	}
	if info.Config.OptStartSeq != floor+1 {
		t.Fatalf("the relay created the consumer again at %d, want the floor's next sequence %d", info.Config.OptStartSeq, floor+1)
	}
}

func TestARelayWhoseOwnRestartDeletedTheConsumerCountsTheSessionWhileItsCreateKeepsFailing(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	rig, fake := newRelayRigOnFakeClock(t, func(relays *sessionRelays) {
		relays.delivery.consumerCounts = newSessionConsumerCounts(met)
	})
	sessionID, standIn, held, _ := sessionWithAHeldFrameOn(t, rig, "ses_own_delete_create_fails_")
	failed := failCreates(t, rig, sessionID, 3)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	awaitCreateFailure(t, failed)
	requireNoConsumer(t, rig.consumers, sessionID)
	at, retry := fake.Now().Add(relayRetryFirst), 2*relayRetryFirst
	fake.AwaitArmedAt(t, "the relay's retry after the create of the restart that deleted the consumer failed", at)
	requireCounts(t, met, outcomeCounts{consumerMissingMetric: 0, sessionsWithoutConsumerMetric: 0})
	for range 2 {
		fake.Set(at)
		awaitCreateFailure(t, failed)
		at = at.Add(retry)
		retry *= 2
		fake.AwaitArmedAt(t, "the relay's retry after its create at the pending start failed", at)
		requireCounts(t, met, outcomeCounts{consumerMissingMetric: 1, sessionsWithoutConsumerMetric: 1})
	}
	fake.Set(at)
	requireFrames(t, standIn.receive(t, 1), held)
	awaitCounts(t, met, outcomeCounts{consumerMissingMetric: 1, sessionsWithoutConsumerMetric: 0})
}

func TestSessionConsumerRegistrationWhileARestartLeftNoConsumerCreatesItAtTheFloor(t *testing.T) {
	t.Parallel()
	rig, fake, sessionID, standIn, held, floor := sessionWithAHeldFrame(t, "ses_registered_in_gap_")
	agent := contracts.LegacyAgentSubject(sessionID)

	failed := failCreates(t, rig, sessionID, 1)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	awaitCreateFailure(t, failed)
	requireNoConsumer(t, rig.consumers, sessionID)
	backlog := []contracts.Envelope{held}
	for range 3 {
		item, _ := rig.storeEvent(t, agent)
		backlog = append(backlog, item)
	}
	retry := fake.Now().Add(relayRetryFirst)
	fake.AwaitArmedAt(t, "the relay's first retry before the next heartbeat", retry)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	info, err := rig.consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer the registration created: %v", err)
	}
	if info.Config.OptStartSeq != floor+1 {
		t.Fatalf("the registration created the consumer at %d, want the floor's next sequence %d, not the stream's end", info.Config.OptStartSeq, floor+1)
	}

	requireFrames(t, standIn.receive(t, len(backlog)), backlog...)
	rig.noneThroughMarker(t, standIn, sessionID)
}

const burstSessions = 200

type burstFrame struct {
	sessionID string
	eventID   string
	seq       uint64
}

type burstStandIn struct {
	frames chan burstFrame
	closed atomic.Bool
}

func startBurstStandIn(t *testing.T, url string, capacity int) *burstStandIn {
	t.Helper()
	conn := testnats.Connect(t, url)
	standIn := &burstStandIn{frames: make(chan burstFrame, capacity)}
	t.Cleanup(func() {
		standIn.closed.Store(true)
		conn.Close()
	})
	prefix := bus.DeliverSubjectPrefix
	if _, err := conn.Subscribe(prefix+"*", func(msg *natsgo.Msg) {
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil {
			t.Errorf("decode a frame on %s: %v", msg.Subject, err)
			return
		}
		seq, err := strconv.ParseUint(msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
		if err != nil {
			t.Errorf("a frame on %s carries stream sequence %q: %v", msg.Subject, msg.Header.Get(bus.RelayHeaderStreamSeq), err)
		}
		for _, reply := range []string{bus.RelayReplyReceived, bus.RelayReplyDone} {
			if err := conn.Publish(msg.Reply, []byte(reply)); err != nil && !(standIn.closed.Load() && errors.Is(err, natsgo.ErrConnectionClosed)) {
				t.Errorf("reply %s to a frame on %s: %v", reply, msg.Subject, err)
			}
		}
		standIn.frames <- burstFrame{sessionID: strings.TrimPrefix(msg.Subject, prefix), eventID: item.EventID, seq: seq}
	}); err != nil {
		t.Fatalf("subscribe the stand-in to every relay subject: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the stand-in's subscription: %v", err)
	}
	return standIn
}

func registerBurst(t *testing.T, port int, sessionIDs []string) {
	t.Helper()
	work := make(chan string)
	type answer struct {
		sessionID string
		refused   bool
		err       error
	}
	answers := make(chan answer, len(sessionIDs))
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for sessionID := range work {
				refused, err := registerConsumerSession(port, sessionID)
				answers <- answer{sessionID, refused, err}
			}
		})
	}
	for _, sessionID := range sessionIDs {
		work <- sessionID
	}
	close(work)
	wg.Wait()
	close(answers)
	for answer := range answers {
		if !answer.refused {
			if answer.err != nil {
				t.Fatal(answer.err)
			}
			continue
		}
		t.Logf("%v; registering again", answer.err)
		testwait.Until(t, "the listener to answer the registration of "+answer.sessionID+" it refused with a 503", func() (string, bool) {
			refused, err := registerConsumerSession(port, answer.sessionID)
			if !refused && err != nil {
				t.Fatal(err)
			}
			return fmt.Sprint(err), !refused
		})
	}
}

func registerConsumerSession(port int, sessionID string) (refused bool, err error) {
	request, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(port)+"/v1/interests/subscribe", strings.NewReader(consumerRegistration(sessionID, "epoch-1")))
	if err != nil {
		return false, err
	}
	request.Header.Set("Authorization", "Bearer "+listenerTestToken)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return false, fmt.Errorf("register %s: %w", sessionID, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return false, fmt.Errorf("register %s: status %d, answer unreadable: %w", sessionID, response.StatusCode, err)
	}
	if response.StatusCode == http.StatusServiceUnavailable {
		if retriedRefusal(body) {
			return true, fmt.Errorf("register %s: status 503: %s", sessionID, strings.TrimSpace(string(body)))
		}
		return false, fmt.Errorf("register %s: status 503 that is no refusal to try again: %s", sessionID, strings.TrimSpace(string(body)))
	}
	var answer subscribeAnswer
	if err := json.Unmarshal(body, &answer); err != nil {
		return false, fmt.Errorf("register %s: status %d, answer unreadable: %w", sessionID, response.StatusCode, err)
	}
	if response.StatusCode != http.StatusOK || answer.Delivery == nil || answer.Delivery.Mode != deliveryModeConsumer {
		return false, fmt.Errorf("register %s: status %d, delivery %+v; want 200 in consumer mode", sessionID, response.StatusCode, answer.Delivery)
	}
	return false, nil
}

func retriedRefusal(body []byte) bool {
	var refusal struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}
	if json.Unmarshal(body, &refusal) != nil {
		return false
	}
	return strings.HasPrefix(refusal.Error, busUnansweredPrefix) || refusal.Reason == string(refusedConsumerError)
}

func TestRetriedRefusalTakesTheBusAndConsumerRefusalsAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		body  string
		retry bool
	}{
		{`{"error":"` + busUnansweredPrefix + `read ses_x's interest record: context deadline exceeded"}`, true},
		{`{"error":"the session consumer could not be created","reason":"` + string(refusedConsumerError) + `"}`, true},
		{`{"error":"the stream holds as many consumers as it allows","reason":"` + string(refusedConsumerLimit) + `"}`, false},
		{`not json`, false},
	} {
		if got := retriedRefusal([]byte(tc.body)); got != tc.retry {
			t.Errorf("retriedRefusal(%s) = %v, want %v", tc.body, got, tc.retry)
		}
	}
}

func awaitPulled(t *testing.T, consumers *bus.SessionConsumers, sessionIDs []string) {
	t.Helper()
	ctx := testwait.Context(t)
	remaining := sessionIDs
	testwait.Until(t, "every session's consumer to have a pull waiting", func() (string, bool) {
		for len(remaining) > 0 {
			sessionID := remaining[0]
			info, err := consumers.Info(ctx, sessionID)
			if err != nil || info.NumWaiting == 0 {
				return fmt.Sprintf("%d without a pull (first: %s): %+v, %v", len(remaining), sessionID, info, err), false
			}
			remaining = remaining[1:]
		}
		return "every consumer has had a pull waiting", true
	})
}

func TestSessionConsumerBurstOfRestartsDeliversEveryBacklog(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	uri := testnats.URL(t)
	const machineID = "relay-burst"
	const perSession = 3
	listener := startListenerProcess(t, binary, uri, machineID)
	listener.waitHealthy(t)
	consumers := observeConsumers(t, uri)
	standIn := startBurstStandIn(t, uri, burstSessions*perSession*2)
	run := id.New()
	sessionIDs := make([]string, burstSessions)
	for i := range sessionIDs {
		sessionIDs[i] = fmt.Sprintf("ses_burst_%s_%03d", run, i)
	}
	registerBurst(t, listener.port, sessionIDs)
	awaitPulled(t, consumers, sessionIDs)

	if err := listener.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the listener: %v", err)
	}
	testwait.Receive(t, "the killed listener to exit", listener.Exited)
	publisher := connectPublisher(t, uri)
	want := map[string][]string{}
	for i := range perSession {
		for _, sessionID := range sessionIDs {
			item := newEnvelope("agent", contracts.LegacyAgentSubject(sessionID), fmt.Sprintf("while the listener was down %d", i))
			if err := publisher.Publish(item); err != nil {
				t.Fatalf("publish to %s: %v", sessionID, err)
			}
			want[sessionID] = append(want[sessionID], item.EventID)
		}
	}

	restarted := startListenerProcess(t, binary, uri, machineID)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the restarted listener's output:\n%s", restarted.Output.String())
		}
	})
	got := map[string][]burstFrame{}
	seen := map[string]map[string]burstFrame{}
	copies := map[string][]burstFrame{}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for _, sessionID := range sessionIDs {
			if len(got[sessionID]) < perSession {
				t.Logf("%s received %d of its %d backlog frames: %+v", sessionID, len(got[sessionID]), perSession, got[sessionID])
			}
		}
	})
	take := func(frame burstFrame) (copied bool) {
		if seen[frame.sessionID] == nil {
			seen[frame.sessionID] = map[string]burstFrame{}
		}
		first, copied := seen[frame.sessionID][frame.eventID]
		if !copied {
			seen[frame.sessionID][frame.eventID] = frame
			got[frame.sessionID] = append(got[frame.sessionID], frame)
			return false
		}
		if first != frame {
			t.Fatalf("%s received event %s again as %+v, not as the message it first received, %+v", frame.sessionID, frame.eventID, frame, first)
		}
		copies[frame.sessionID] = append(copies[frame.sessionID], frame)
		return true
	}
	for missing := burstSessions * perSession; missing > 0; {
		if !take(testwait.Receive(t, "a backlog frame after the listener's restart", standIn.frames)) {
			missing--
		}
	}
	t.Logf("every session had its backlog after the listener's restart")
	for late := true; late; {
		select {
		case frame := <-standIn.frames:
			if !take(frame) {
				t.Fatalf("%s received %s, an event it was never sent, after its whole backlog", frame.sessionID, frame.eventID)
			}
			t.Logf("%s received a late copy of %s (stream sequence %d)", frame.sessionID, frame.eventID, frame.seq)
		default:
			late = false
		}
	}
	output := restarted.Output.String()
	for sessionID, sent := range copies {
		cause := relayCopyCause(output, sessionID)
		if cause == "" {
			t.Fatalf("%s received %d copies (%+v) and the restarted listener logged no pause or restart at the ack floor for it: a copy with no cause is a duplicate", sessionID, len(sent), sent)
		}
		t.Logf("%s received %d copies, at least once: the relay logged %q", sessionID, len(sent), cause)
	}
	for _, sessionID := range sessionIDs {
		frames := got[sessionID]
		events := make([]string, len(frames))
		for i, frame := range frames {
			events[i] = frame.eventID
			if i > 0 && frame.seq <= frames[i-1].seq {
				t.Fatalf("the frames of %s are out of stream order: %+v", sessionID, frames)
			}
		}
		if strings.Join(events, ",") != strings.Join(want[sessionID], ",") {
			t.Fatalf("%s received %v, want each of %v, in order", sessionID, events, want[sessionID])
		}
	}
}

var relayCopyCauses = []string{"session relay paused: the session answered no frame within the receipt wait", "restarting at the ack floor"}

func relayCopyCause(output, sessionID string) string {
	return relayLineAmong(output, sessionID, relayCopyCauses)
}

func relayLineAmong(output, sessionID string, causes []string) string {
	for line := range strings.SplitSeq(output, "\n") {
		var record struct {
			Msg       string `json:"msg"`
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal([]byte(line), &record) != nil || record.SessionID != sessionID {
			continue
		}
		for _, cause := range causes {
			if strings.Contains(record.Msg, cause) {
				return record.Msg
			}
		}
	}
	return ""
}
