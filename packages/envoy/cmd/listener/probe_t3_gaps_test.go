//go:build testhooks

package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestProbeGapA30DayStoreThatIsNotOpenCountsAsARecord(t *testing.T) {
	t.Parallel()
	const before, read, after = "ses_gap_readable", "ses_gap_moves_unread", "ses_gap_both_unread"
	rig := newSessionConsumerRig(t)
	records := followMoves(t, rig)
	records.look(t)
	rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
	rig.subscribe(t, consumerRegistration(before, "epoch-1"))
	records.reads.fail.Store(true)
	rig.subscribe(t, consumerRegistration(read, "epoch-1"))
	js := rig.harness.client.JS()
	if err := js.DeleteKeyValue(bus.KnownSessionBucket); err != nil {
		t.Fatal(err)
	}
	rig.refusedSubscribe(t, consumerRegistration(after, "epoch-1")).requireRefused(t, http.StatusServiceUnavailable, "path_unknown")
	rig.requireNoConsumer(t, after)
	if _, err := js.KeyValue(bus.KnownSessionBucket); !errors.Is(err, natsgo.ErrBucketNotFound) {
		t.Fatalf("the bucket of the 30-day records came back in the middle of the test: %v", err)
	}
}

func TestProbeGapARegistrationBesideItsOwnCreateHearsOfTheMove(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*native.Transfer){"open": moveOpen, "new_side": moveEnded(native.SideNative, false)} {
		t.Run(name, func(t *testing.T) {
			session := "ses_gap_create_" + name
			rig := newSessionConsumerRig(t)
			rig.deps.clock, rig.deps.consumers.clock = clock.Real(), clock.Real()
			records := followMoves(t, rig)
			held := holdCreates(t, rig, session, nil)
			defer held.let()
			rig.subscribe(t, consumerRegistration(session, "epoch-1"))
			records.put(t, session, change)
			rig.refusedSubscribe(t, consumerRegistration(session, "epoch-1")).requireRefused(t, http.StatusServiceUnavailable, "path_elsewhere")
			rig.refusedSubscribe(t, consumerRegistration(session, "epoch-1", otherTopic)).requireRefused(t, http.StatusServiceUnavailable, "path_elsewhere")
		})
	}
}

func TestProbeGapARepairOfAConsumerThatLeftANote(t *testing.T) {
	t.Parallel()
	for name, begin := range map[string]func(t *testing.T, r *moveRecords, id string){
		"each_read_fails": func(_ *testing.T, r *moveRecords, _ string) { r.reads.fail.Store(true) },
		"damaged":         func(t *testing.T, r *moveRecords, id string) { r.damage(t, id) },
		"new_side":        func(t *testing.T, r *moveRecords, id string) { r.put(t, id, moveEnded(native.SideNative, false)) },
	} {
		t.Run(name, func(t *testing.T) {
			session, token := "ses_gap_repair_"+name, "access-token-of-gap-"+name
			rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			records := followMoves(t, rig.sessionConsumerRig)
			edge := newEdgeRigServingOn(t, []string{"PRIV"}, rig)
			says := sessionAnswer(session, "outside@example.com", edge.caller.JKT())
			says.Projects, says.StoredPath, says.StoredPathPlace = []string{"PRIV"}, "none", new(int64(0))
			edge.broker.Says(token, says)
			if answer := edge.subscribe(t, token, session); answer.Code != http.StatusOK {
				t.Fatalf("registered at none with the number 0: %d %s", answer.Code, answer.Body)
			}
			begin(t, records, session)
			delivery := rig.deps.consumers
			if deleted, _, err := delivery.consumers.DeleteAnswered(testwait.Context(t), session, nil); err != nil || !deleted.Deleted || !rig.noted(t, session) {
				t.Fatalf("the delete = %+v, %v; want the consumer deleted and its place noted", deleted, err)
			}
			if repair := delivery.repairRegistered(testwait.Context(t), rig.deps, session, repairFloor{}, repairAfterDelete); repair.created || repair.confirmed {
				t.Fatalf("the repair = %+v, want no consumer made", repair)
			}
			rig.requireNoConsumer(t, session)
		})
	}
}

func TestProbeGapReadsThatHangAtTheStartOfATermHoldNoSession(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	records := followMoves(t, rig.sessionConsumerRig)
	records.look(t)
	sessions := rig.subscribeMany(t, 40)
	for _, session := range sessions {
		rig.storeEvent(t, contracts.LegacyAgentSubject(session))
	}
	all := startSessionStandIn(t, rig.url, "*", answerDone)
	records.reads.holdUntil(make(chan struct{}))
	before, at := records.reads.asked.Load(), time.Now()
	rig.relays.setOwned(true)
	all.receive(t, len(sessions))
	took := time.Since(at)
	t.Logf("while each read hung, %d sessions got their first message within %s, with %d reads", len(sessions), took.Round(time.Millisecond), records.reads.asked.Load()-before)
	if took > 6*time.Second {
		t.Errorf("WRONG the sessions waited %s for a read that hangs", took)
	}
}

func TestProbeGapATermServesNoSessionWhoseMoveIsOpen(t *testing.T) {
	t.Parallel()
	const session = "ses_gap_open_before_the_term"
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	looks := clocktest.New(time.Now())
	records := followMovesOn(t, rig.sessionConsumerRig, looks)
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	records.look(t)
	standIn := startSessionStandIn(t, rig.url, session, answerDone)
	rig.storeEvent(t, contracts.LegacyAgentSubject(session))
	records.put(t, session, moveOpen)

	released := make(chan struct{})
	records.reads.holdUntil(released)
	rig.relays.setOwned(true)
	waits := looks.Now().Add(2 * time.Second)
	waitFor(t, "the relay to wait for the look, or to deliver without it", func() bool {
		return len(standIn.frames) > 0 || slices.ContainsFunc(looks.Armed(), waits.Equal)
	})
	t.Logf("the relay began: %d frames before the look", len(standIn.frames))
	close(released)
	rig.requireNothingDelivered(t, standIn, session)
}

func TestProbeGapHeartbeatsOnTheNewPathPastTheLapse(t *testing.T) {
	t.Parallel()
	const session = "ses_gap_beats_past_the_lapse"
	rig := newSweepRig(t)
	records := followMoves(t, rig.sessionConsumerRig)
	rig.subscribe(t, consumerRegistration(session, "e"))
	rig.subscribe(t, consumerRegistration(session, "e"))
	waits := rig.store(t, contracts.LegacyAgentSubject(session))
	records.put(t, session, moveEnded(native.SideNative, false))
	records.look(t)
	const beats = 8
	for i := range beats {
		answer := httptest.NewRecorder()
		rig.mux.ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(session, "e"))))
		if answer.Code != http.StatusServiceUnavailable {
			t.Errorf("WRONG heartbeat %d on the new path: %d, want 503", i, answer.Code)
		}
		rig.now.advance(sweepLapse / (beats - 2))
	}
	rig.sweep.pass(testwait.Context(t))
	info, err := rig.consumers.Info(testwait.Context(t), session)
	t.Logf("after the lapse and the sweep: a consumer stands %t (%v), noted %t", info != nil, err, rig.noted(t, session))
	if !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Errorf("WRONG a consumer stands beside the new path after the lapse: %v", err)
	}
	if !rig.noted(t, session) {
		t.Error("WRONG the place is lost after the lapse")
	}
	records.put(t, session, moveEnded(native.SideLegacy, true))
	answer := rig.subscribe(t, consumerRegistration(session, "e-2"))
	if answer.Delivery == nil || answer.Delivery.ConsumerStart > waits || answer.Delivery.Gap != nil && *answer.Delivery.Gap {
		t.Errorf("WRONG back on the old side: %s, want a start at %d or before it, and no gap", answer.raw, waits)
	}
}

func TestProbeGapAHeartbeatPastTheTrustWhileTheSideIsNotKnown(t *testing.T) {
	t.Parallel()
	whileTheSideIsNotKnown(t, func(t *testing.T, begin func(*moveRecords, string)) {
		c, s := newCauseCase(t, causeRigConfig{}), newCauseSession(t, "gap_trust_ends", "notifications.team.moves")
		records := followMoves(t, c.a.sessionConsumerRig)
		moment := c.trustClock()
		c.register(t, s, "the first registration", wantFullPath)
		awaitPulled(t, c.a.consumers, []string{s.id})
		c.register(t, s, "the heartbeat after it", wantUnchangedPath)
		created := c.a.created(t, s.id)
		begin(records, s.id)
		asked := records.reads.asked.Load()
		moment.Advance(registrationTrustedFor(s.id))
		c.register(t, s, "the first heartbeat past the trust, while the side is not known", wantFullPath)
		c.register(t, s, "the one after it", wantFullPath)
		if records.reads.asked.Load() == asked {
			t.Error("WRONG no heartbeat asked for the side")
		}
		standIn := startSessionStandIn(t, c.url, s.id, answerDone)
		event, _ := c.a.storeEvent(t, "notifications.team.moves")
		requireFrames(t, standIn.receive(t, 1), event)
		c.a.requireSameConsumer(t, s.id, created)
	})
}

func TestProbeGapAnOpenSocketThatFirstMeetsAClosedRecord(t *testing.T) {
	t.Parallel()
	const moves = "ses_gap_socket"
	rig := newRelaySocketRig(t)
	registrations := newSessionConsumerRig(t)
	records := followMoves(t, registrations)
	rig.sockets.delivery = registrations.deps.consumers
	records.look(t)
	rig.broker.Says("access-token-of-"+moves, relaySocketAnswer(moves, rig.caller.JKT(), time.Hour, relaySocketProject))
	open := rig.openWith(t, moves, "access-token-of-"+moves)
	records.put(t, moves, moveEnded(native.SideNative, false))
	if code, reason := open.closeCode(listenerWaitBound(t)); code != websocket.CloseTryAgainLater || reason != "path_elsewhere" {
		t.Fatalf("the open socket closed %d %q, want %d path_elsewhere", code, reason, websocket.CloseTryAgainLater)
	}
	_, response, err := rig.dialAs(t, moves, rig.upgradeHeader(t, moves, "access-token-of-"+moves), relaySubprotocol)
	if err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("a new socket = %v (%s), want 503", err, describeUpgrade(response))
	}
}
