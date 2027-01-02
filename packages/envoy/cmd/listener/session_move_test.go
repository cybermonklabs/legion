package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/sessionpath"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const otherTopic = "notifications.slack.C0MOVE"

type moveRecords struct {
	js       jetstream.JetStream
	delivery *sessionDelivery
	reads    *moveReads
	looks    <-chan struct{}
}

type moveReads struct {
	bus.Requester
	asked    atomic.Int64
	heard    atomic.Pointer[func(request []byte)]
	fail     atomic.Bool
	wait     atomic.Pointer[func(context.Context)]
	answered atomic.Pointer[func()]
}

func (r *moveReads) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	r.asked.Add(1)
	if heard := r.heard.Load(); heard != nil {
		(*heard)(data)
	}
	if r.fail.Load() {
		return nil, errors.New("no answer")
	}
	if wait := r.wait.Load(); wait != nil {
		(*wait)(ctx)
	}
	answer, err := r.Requester.RequestWithContext(ctx, subject, data)
	if answered := r.answered.Swap(nil); answered != nil {
		(*answered)()
	}
	return answer, err
}

func (r *moveReads) holdUntil(released <-chan struct{}) {
	wait := func(ctx context.Context) {
		select {
		case <-released:
		case <-ctx.Done():
		}
	}
	r.wait.Store(&wait)
}

func followMoves(t *testing.T, rig *sessionConsumerRig) *moveRecords {
	t.Helper()
	return followMovesOn(t, rig, clock.Real())
}

func openMoveRecords(t *testing.T, url string) *moveRecords {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(testwait.Context(t), jetstream.StreamConfig{
		Name: "KV_" + native.TransfersBucket, Subjects: []string{"$KV." + native.TransfersBucket + ".>"},
		MaxMsgsPerSubject: 1, Storage: jetstream.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: "n7Kd2pQwZr9xLmTa"},
	}); err != nil {
		t.Fatal(err)
	}
	return &moveRecords{js: js}
}

func followMovesOn(t *testing.T, rig *sessionConsumerRig, clk clock.Clock) *moveRecords {
	t.Helper()
	if relays, has := rig.deps.consumers.relay.(*sessionRelays); has && relays.owned.Load() {
		t.Fatal("the rig's relays own their sessions already, and their loop reads the records of moves: follow the records first, as main.go does")
	}
	records, delivery, api := openMoveRecords(t, testnats.URL(t)), rig.deps.consumers, bus.TransferReads(rig.harness.client)
	records.delivery, records.reads = delivery, &moveReads{Requester: api.Requests}
	api.Requests = records.reads
	ctx, cancel := context.WithCancel(context.Background())
	delivery.followRecords(ctx, sessionpath.New(sessionpath.Options{API: api, Clock: clk, Logger: delivery.logger.Slog()}))
	delivery.sessions = rig.deps.sessions
	delivery.followMarks()
	t.Cleanup(func() {
		cancel()
		if records.looks != nil {
			testwait.ReceiveInCleanup(t, "the looks at the records to end", records.looks)
		}
		delivery.handedOver.work.Wait()
		delivery.returned.work.Wait()
	})
	return records
}

func (r *moveRecords) follow() {
	r.looks = r.delivery.startFollowingPaths(r.delivery.handedOver.ctx)
}

func (r *moveRecords) look(t *testing.T) {
	t.Helper()
	r.follow()
	waitFor(t, "the first look at the records of moves", func() bool { return !r.delivery.paths.Measure().Complete.IsZero() })
}

func (r *moveRecords) awaitReadAsOld(t *testing.T, sessionID string) {
	t.Helper()
	waitFor(t, "a read that finds the session on the old path", func() bool {
		return r.delivery.paths.Ask(testwait.Context(t), sessionID, nil).Side == sessionpath.Old
	})
}

func (r *moveRecords) write(t *testing.T, sessionID string, value []byte) {
	t.Helper()
	if _, err := r.js.Publish(testwait.Context(t), "$KV."+native.TransfersBucket+"."+sessionID, value); err != nil {
		t.Fatal(err)
	}
}

func (r *moveRecords) put(t *testing.T, sessionID string, change func(*native.Transfer)) {
	t.Helper()
	at := time.Date(2026, 3, 2, 10, 2, 11, 0, time.UTC)
	record := native.Transfer{
		State: native.TransferOpen, SessionID: sessionID, TransferID: strings.Repeat("a", 32), To: native.SideNative,
		OpenedAt: at, Run: strings.Repeat("b", 32), Log: "n7Kd2pQwZr9xLmTa",
		Step: native.TransferStepAsk, StepSince: at, PathLink: strings.Repeat("c", 64),
	}
	change(&record)
	raw, err := native.EncodeTransfer(record)
	if err != nil {
		t.Fatal(err)
	}
	r.write(t, sessionID, raw)
}

func (r *moveRecords) damage(t *testing.T, sessionID string) {
	t.Helper()
	r.write(t, sessionID, []byte("no record"))
}

func (r *moveRecords) sayUnknown(t *testing.T, sessionID string) {
	t.Helper()
	raw, err := native.EncodeTransfer(native.Transfer{State: native.TransferUnknown, SessionID: sessionID})
	if err != nil {
		t.Fatal(err)
	}
	r.write(t, sessionID, raw)
}

func moveOpen(*native.Transfer) {}

func moveMade(side native.Side) func(*native.Transfer) {
	return func(r *native.Transfer) {
		r.Change = &native.TransferChange{TransferID: r.TransferID, Place: 1, Link: strings.Repeat("d", 64), At: r.OpenedAt, Side: side}
		if side == native.SideNative {
			r.Change.Start = &native.TransferStart{Seq: 41, Source: native.StartSourceServer, Log: r.Log, Topics: []string{otherTopic}}
		}
	}
}

func moveEnded(side native.Side, kept bool) func(*native.Transfer) {
	return func(r *native.Transfer) {
		r.State, r.Step, r.StepSince, r.PathLink, r.Kept = native.TransferClosed, "", time.Time{}, "", kept
		moveMade(side)(r)
	}
}

func moveDeletes(r *native.Transfer) {
	moveMade(native.SideNative)(r)
	r.Step, r.Delete = native.TransferStepDelete, true
}

func TestARegistrationIsAnsweredByTheSideThatServesTheSession(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	records := followMoves(t, rig)
	for _, c := range []struct {
		session string
		record  func(*native.Transfer)
		refused string
	}{
		{"ses_never_moved", nil, ""},
		{"ses_move_open", moveOpen, "path_elsewhere"},
		{"ses_on_native", moveEnded(native.SideNative, false), "path_elsewhere"},
		{"ses_back_on_legacy", moveEnded(native.SideLegacy, true), ""},
	} {
		t.Run(c.session, func(t *testing.T) {
			if c.record != nil {
				records.put(t, c.session, c.record)
			}
			if c.refused == "" {
				rig.subscribe(t, consumerRegistration(c.session, "epoch-1"))
				if _, err := rig.consumers.Info(testwait.Context(t), c.session); err != nil {
					t.Fatalf("the consumer of %s: %v", c.session, err)
				}
				return
			}
			rig.refusedSubscribe(t, consumerRegistration(c.session, "epoch-1")).requireRefused(t, http.StatusServiceUnavailable, c.refused)
			rig.requireNoConsumer(t, c.session)
			rig.requireNothingWritten(t, c.session)
		})
	}
}

func TestASideThatIsNotKnownKeepsWhatStandsAndMakesNothingNew(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	records := followMoves(t, rig)
	const stands, first = "ses_stands", "ses_first"
	rig.subscribe(t, consumerRegistration(stands, "epoch-1"))
	before, err := rig.consumers.Info(testwait.Context(t), stands)
	if err != nil {
		t.Fatal(err)
	}
	records.damage(t, stands)
	records.damage(t, first)

	for range 2 {
		rig.subscribe(t, consumerRegistration(stands, "epoch-2"))
	}
	rig.refusedSubscribe(t, consumerRegistration(stands, "epoch-2", otherTopic)).requireRefused(t, http.StatusServiceUnavailable, "path_unknown")
	rig.refusedSubscribe(t, consumerRegistration(first, "epoch-1")).requireRefused(t, http.StatusServiceUnavailable, "path_unknown")
	rig.requireNoConsumer(t, first)
	after, err := rig.consumers.Info(testwait.Context(t), stands)
	if err != nil {
		t.Fatal(err)
	}
	if !after.Created.Equal(before.Created) || after.Config.FilterSubject != before.Config.FilterSubject || !slices.Equal(after.Config.FilterSubjects, before.Config.FilterSubjects) {
		t.Fatalf("the consumer that stood is now %+v, was %+v", after.Config, before.Config)
	}

	if _, err := rig.consumers.DeleteHandedOver(testwait.Context(t), stands); err != nil {
		t.Fatal(err)
	}
	rig.refusedSubscribe(t, consumerRegistration(stands, "epoch-3")).requireRefused(t, http.StatusServiceUnavailable, "path_unknown")
	rig.requireNoConsumer(t, stands)
}

func TestAPromisedStartWaitsUntilTheSideIsKnown(t *testing.T) {
	t.Parallel()
	const session = "ses_promised_start_waits"
	rig := newSessionConsumerRig(t)
	records := followMoves(t, rig)
	promised := rig.store(t, contracts.LegacyAgentSubject("ses_another"))
	rig.store(t, contracts.LegacyAgentSubject(session))
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	if start := rig.startSeq(t, session); start <= promised {
		t.Fatalf("control: the consumer starts at %d, want it after %d", start, promised)
	}
	created, entry := rig.created(t, session), rig.entry(t, session)
	entry.ConsumerStart, entry.ConsumerCreatedAt = promised, time.Time{}
	entry.MarkConsumerUnconfirmed()
	if err := rig.harness.sessions.Put(session, entry); err != nil {
		t.Fatal(err)
	}
	records.damage(t, session)
	rig.subscribe(t, consumerRegistration(session, "epoch-2"))
	rig.requireSameConsumer(t, session, created)
	records.put(t, session, moveEnded(native.SideLegacy, true))
	rig.subscribe(t, consumerRegistration(session, "epoch-3"))
	if start := rig.startSeq(t, session); start != promised {
		t.Fatalf("once the side is known the consumer starts at %d, want the promised start %d", start, promised)
	}
}

func TestASessionBackWithoutAPlaceGetsTheOldestKeptMessagesAndIsTold(t *testing.T) {
	t.Parallel()
	const session = "ses_back_without_place"
	rig := newSessionConsumerRig(t)
	records := followMoves(t, rig)
	rig.store(t, contracts.LegacyAgentSubject("ses_another"))
	rig.store(t, contracts.LegacyAgentSubject(session))
	records.put(t, session, moveEnded(native.SideLegacy, false))
	answer := rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	if answer.Delivery == nil || answer.Delivery.Gap == nil || !*answer.Delivery.Gap || answer.Delivery.ConsumerStart != 1 {
		t.Fatalf("answer %s, want a gap and the consumer at the stream's first message", answer.raw)
	}
}

func TestAnUnreadRecordMakesAConsumerOnlyForASessionThatIsNew(t *testing.T) {
	t.Parallel()
	const isNew, known, held, stands, closed = "ses_unread_new", "ses_unread_known", "ses_unread_held", "ses_unread_stands", "ses_unread_and_not_open"
	rig := newSessionConsumerRig(t)
	records := followMoves(t, rig)
	records.look(t)
	rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
	for _, id := range []string{known, held} {
		recordKnown(t, rig.deps.known, session.KnownSession{SessionID: id})
	}
	rig.subscribe(t, consumerRegistration(stands, "epoch-1"))
	created := rig.created(t, stands)
	rig.store(t, contracts.LegacyAgentSubject(held))
	promised := session.SessionEntry{MachineID: "another-listener", AdmissionToken: session.NewAdmissionToken("", ""), Delivery: session.DeliveryConsumer, ConsumerStart: 1, Projects: []string{}}
	promised.MarkConsumerUnconfirmed()
	if err := rig.harness.sessions.Put(held, promised); err != nil {
		t.Fatal(err)
	}
	records.reads.fail.Store(true)
	rig.subscribe(t, consumerRegistration(isNew, "epoch-1"))
	rig.refusedSubscribe(t, consumerRegistration(known, "epoch-1")).requireRefused(t, http.StatusServiceUnavailable, "path_unknown")
	rig.requireNoConsumer(t, known)
	if answer := rig.subscribe(t, consumerRegistration(held, "epoch-1")); answer.Delivery == nil || answer.Delivery.ConsumerStart != 1 {
		t.Fatalf("answer %s, want the consumer at the start that the session's record promises", answer.raw)
	}
	rig.subscribe(t, consumerRegistration(stands, "epoch-2"))
	rig.requireSameConsumer(t, stands, created)

	if err := rig.harness.client.JS().DeleteKeyValue(bus.KnownSessionBucket); err != nil {
		t.Fatal(err)
	}
	rig.refusedSubscribe(t, consumerRegistration(closed, "epoch-1")).requireRefused(t, http.StatusServiceUnavailable, "path_unknown")
	rig.requireNoConsumer(t, closed)
}

func TestThePathThatOneListenerHearsStopsTheOthers(t *testing.T) {
	t.Parallel()
	for name, elsewhere := range map[string]ciphertoken.Introspection{"native": {StoredPath: "native", StoredPathPlace: new(int64(0))}, "ended": {StoredPath: "ended"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			session := "ses_heard_" + name
			serves, hears := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax), newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			records := followMoves(t, serves.sessionConsumerRig)
			records.look(t)
			followMoves(t, hears.sessionConsumerRig).look(t)
			standby := newEdgeRigServingOn(t, []string{"PRIV"}, hears)
			hears.relays.clearOwned(nil)
			serves.relays.setOwned(endlessTerm())
			registers := func(says ciphertoken.Introspection, status int) {
				t.Helper()
				answer := sessionAnswer(session, "outside@example.com", standby.caller.JKT())
				answer.Projects, answer.StoredPath, answer.StoredPathPlace = []string{"PRIV"}, says.StoredPath, says.StoredPathPlace
				token := "access-token-of-" + session + "-" + says.StoredPath
				standby.broker.Says(token, answer)
				if response := standby.subscribe(t, token, session); response.Code != status {
					t.Fatalf("a heartbeat at %s was answered %d %s, want %d", says.StoredPath, response.Code, response.Body, status)
				}
			}
			standIn := startSessionStandIn(t, serves.url, session, answerDone)
			serves.subscribe(t, consumerRegistration(session, "epoch-1"))
			serves.noneThroughMarker(t, standIn, session)

			registers(elsewhere, http.StatusServiceUnavailable)
			stopped, _ := relayHandOverLines(relayCancelPathElsewhere)
			waitFor(t, "the relay of the listener that serves to stop", func() bool {
				return len(linesIn(serves.harness.logs.String(), stopped, map[string]any{"session_id": session, "reason": relayCancelPathElsewhere.String()})) > 0
			})
			waits, _ := serves.storeEvent(t, contracts.LegacyAgentSubject(session))

			starts := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			if err := starts.deps.sessions.WaitForCacheReady(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			takes := func(when string, answer sessionpath.Answer) {
				t.Helper()
				if answer.Side != sessionpath.NotOld {
					t.Errorf("a listener that starts now takes the session's side as %d %s its first look at the records, want %d", answer.Side, when, sessionpath.NotOld)
				}
			}
			first := followMoves(t, starts.sessionConsumerRig)
			takes("before", starts.deps.consumers.askSide(testwait.Context(t), session, nil))
			first.look(t)
			takes("after", starts.deps.consumers.lastSide(session, nil))
			if waiting := len(standIn.frames); waiting != 0 {
				t.Errorf("%d frames reached a session on another path, want none", waiting)
			}

			registers(ciphertoken.Introspection{StoredPath: "legacy", StoredPathPlace: new(int64(0))}, http.StatusOK)
			standIn.noneBefore(t, waits)
		})
	}
}

func TestAListenerWhoseLookFailedStopsForAPathThatAnotherHeardOnceItsLooksAreGood(t *testing.T) {
	t.Parallel()
	const session = "ses_heard_while_unread"
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	looks := clocktest.New(time.Now())
	records := followMovesOn(t, rig.sessionConsumerRig, looks)
	records.look(t)
	look := func(what string, fails bool) {
		t.Helper()
		records.reads.fail.Store(fails)
		looks.AwaitArmedAt(t, "the time of "+what, looks.Now().Add(sessionpath.LookEvery))
		looks.Advance(sessionpath.LookEvery)
		looks.AwaitArmedAt(t, what+" to end", looks.Now().Add(sessionpath.LookEvery))
	}
	rig.relays.setOwned(endlessTerm())
	standIn := startSessionStandIn(t, rig.url, session, answerDone)
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	rig.noneThroughMarker(t, standIn, session)
	look("a look that fails", true)

	sessions := rig.deps.sessions
	if err := sessions.MarkServedElsewhere(testwait.Context(t), session, records.delivery.untold(session), nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the word of another listener", func() bool { return records.delivery.untold(session) == "" })
	rig.noneThroughMarker(t, standIn, session)

	look("a good look", false)
	stopped, _ := relayHandOverLines(relayCancelPathElsewhere)
	waitFor(t, "the relay to stop", func() bool {
		return len(linesIn(rig.harness.logs.String(), stopped, map[string]any{"session_id": session, "reason": relayCancelPathElsewhere.String()})) > 0
	})

	records.put(t, session, func(r *native.Transfer) {
		r.State, r.Step, r.StepSince, r.PathLink = native.TransferClosed, "", time.Time{}, ""
	})
	look("a look at a record that names no change", false)
	if side := records.delivery.lastSide(session, nil).Side; side != sessionpath.NotOld {
		t.Errorf("after a move that changed nothing the side is %d, want %d: the mark of the other listener still stands", side, sessionpath.NotOld)
	}
}

func TestNoSocketServesASessionThatMoves(t *testing.T) {
	t.Parallel()
	const moves, stays = "ses_socket_moves", "ses_socket_stays"
	rig := newRelaySocketRig(t)
	registrations := newSessionConsumerRig(t)
	records := followMoves(t, registrations)
	rig.sockets.delivery = registrations.deps.consumers
	open := map[string]*relaySocketClient{}
	for _, session := range []string{moves, stays} {
		rig.broker.Says("access-token-of-"+session, relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketProject))
		open[session] = rig.openWith(t, session, "access-token-of-"+session)
	}

	records.put(t, moves, moveOpen)
	openUnlessRefused := func(what string) *relaySocketClient {
		t.Helper()
		client, response, err := rig.dialAs(t, moves, rig.upgradeHeader(t, moves, "access-token-of-"+moves), relaySubprotocol)
		if err == nil {
			return client
		}
		if response == nil || response.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("%s = %v (%s), want 503", what, err, describeUpgrade(response))
		}
		requireUpgradeCode(t, what, response, "path_elsewhere")
		return nil
	}
	requireRefused := func(what string) {
		t.Helper()
		if openUnlessRefused(what) != nil {
			t.Fatalf("%s was opened, want 503 path_elsewhere", what)
		}
	}
	requireRefused("a new socket of a session that moves")
	if code, reason := open[moves].closeCode(listenerWaitBound(t)); code != websocket.CloseTryAgainLater || reason != "path_elsewhere" {
		t.Fatalf("the open socket of a session that moves closed %d %q, want %d path_elsewhere", code, reason, websocket.CloseTryAgainLater)
	}
	open[stays].stillOpen(10*relaySocketTestCheck, "a session that stays")

	records.reads.fail.Store(true)
	requireRefused("a new socket of a session that moves, while the records cannot be read")
	rig.openWith(t, stays, "access-token-of-"+stays).stillOpen(10*relaySocketTestCheck, "a session that stays, while the records cannot be read")
	records.reads.fail.Store(false)

	records.put(t, moves, moveEnded(native.SideLegacy, true))
	back := testwait.Until(t, "the listener to open a socket of a session that is back", func() (*relaySocketClient, bool) {
		client := openUnlessRefused("a new socket of a session that is back")
		return client, client != nil
	})
	back.stillOpen(10*relaySocketTestCheck, "a session that is back")
}

func TestARepairLeavesASessionThatTheListenerDoesNotServe(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	records := followMoves(t, rig)
	for session, write := range map[string]func(string){
		"ses_repair_moves":   func(id string) { records.put(t, id, moveOpen) },
		"ses_repair_damaged": func(id string) { records.damage(t, id) },
	} {
		rig.subscribe(t, consumerRegistration(session, "epoch-1"))
		if _, found, err := rig.deps.consumers.registeredTarget(testwait.Context(t), rig.deps, session, repairFloor{}, "a test"); err != nil || found != registeredTargetBuilt {
			t.Fatalf("%s before its move: finding %d, %v; want a target", session, found, err)
		}
		write(session)
		if _, found, err := rig.deps.consumers.registeredTarget(testwait.Context(t), rig.deps, session, repairFloor{}, "a test"); err != nil || found != registeredReadFailed {
			t.Fatalf("%s: finding %d, %v; want no target", session, found, err)
		}
	}
}

func TestAMoveEndsTheWaitForACreateThatGotNoAnswer(t *testing.T) {
	t.Parallel()
	const session = "ses_moves_while_starting"
	var records *moveRecords
	r := startUnansweredCreate(t, session, func(rig *sessionConsumerRig) { records = followMoves(t, rig) })
	look := r.unsent.Add(firstCreateLook(session))
	r.fake.AwaitArmedAt(t, "the relay's first look for the consumer", look)
	records.put(t, session, moveOpen)
	r.fake.Set(look)
	if !r.relays.runs.wait(testwait.Context(t)) {
		t.Fatal("the relay still looks for the consumer of a session that another path serves")
	}
	r.refusedSubscribe(t, consumerRegistration(session, "epoch-1")).requireRefused(t, http.StatusServiceUnavailable, "path_elsewhere")
	if !r.deps.consumers.consumers.CreateUnderWay(session) {
		t.Fatal("the create is settled, want it under way: nothing above was asked beside it")
	}
}

func TestTheConsumerGoesOnceTheRecordPermitsIt(t *testing.T) {
	t.Parallel()
	const session = "ses_consumer_goes"
	rig := newSessionConsumerRig(t)
	records := followMoves(t, rig)
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	records.put(t, session, moveDeletes)
	delivery := rig.deps.consumers
	delivery.askSide(testwait.Context(t), session, nil)
	delivery.handedOver.work.Wait()
	rig.requireNoConsumer(t, session)
	if rig.noted(t, session) {
		t.Fatal("the delete wrote a note of the session's place, want none: the record holds it")
	}
}

func TestAListenerWithoutTheConsumerGrantLeavesTheDeleteToAnother(t *testing.T) {
	t.Parallel()
	const session = "ses_no_grant"
	rig := newSessionConsumerRig(t)
	records := followMoves(t, rig)
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	delivery := rig.deps.consumers
	delivery.noConsumerGrant = true
	records.put(t, session, moveDeletes)
	if answer := delivery.askSide(testwait.Context(t), session, nil); answer.Side != sessionpath.NotOld || !answer.Delete {
		t.Fatalf("the answer = %+v, want the session on its way, and the delete permitted", answer)
	}
	delivery.handedOver.work.Wait()
	rig.requireConsumer(t, session)
}

func TestAStartThatOnlyTheListenerHoldsIsWrittenDownWhenTheSessionMoves(t *testing.T) {
	t.Parallel()
	const session = "ses_start_held"
	rig := newSessionConsumerRig(t)
	records := followMoves(t, rig)
	rig.store(t, contracts.LegacyAgentSubject(session))
	delivery := rig.deps.consumers
	delivery.keepCreateFailure(session, createFailure{start: 1, cause: "a test"})
	records.put(t, session, moveOpen)
	rig.refusedSubscribe(t, consumerRegistration(session, "epoch-1")).requireRefused(t, http.StatusServiceUnavailable, "path_elsewhere")
	delivery.handedOver.work.Wait()
	if !rig.noted(t, session) {
		t.Fatal("no note of the session's place, want the start that the listener held")
	}
	if failure := delivery.createFailureOf(session); failure.start != 0 {
		t.Fatalf("the listener still holds the start %d that it wrote down", failure.start)
	}
}

func (rig *sessionConsumerRig) noted(t *testing.T, sessionID string) bool {
	t.Helper()
	return rig.note(t, sessionID) != nil
}

func (rig *sessionConsumerRig) note(t *testing.T, sessionID string) *bus.SessionResumeRecord {
	t.Helper()
	last, err := rig.harness.client.LastStoredMessage(testwait.Context(t), bus.SessionResumeSubject(sessionID))
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	note := &bus.SessionResumeRecord{}
	if err := json.Unmarshal(last.Data, note); err != nil {
		t.Fatal(err)
	}
	return note
}

func TestARelayStopsForAMoveAndStartsAgainAfterTheWayBack(t *testing.T) {
	t.Parallel()
	const session = "ses_relay_moves"
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	records := followMoves(t, rig.sessionConsumerRig)
	records.look(t)
	rig.relays.setOwned(endlessTerm())
	delivery := rig.deps.consumers
	standIn := startSessionStandIn(t, rig.url, session, answerDone)
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	first, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(session))
	standIn.noneBefore(t, first)

	records.put(t, session, moveOpen)
	delivery.paths.Ask(testwait.Context(t), session, nil)
	delivery.pathMoved(session)
	stopped, _ := relayHandOverLines(relayCancelPathElsewhere)
	waitFor(t, "the session's relay to stop", func() bool {
		return len(linesIn(rig.harness.logs.String(), stopped, map[string]any{"session_id": session, "reason": relayCancelPathElsewhere.String()})) > 0
	})
	second, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(session))
	if waiting := len(standIn.frames); waiting != 0 {
		t.Fatalf("%d frames reached a session on the move, want none", waiting)
	}

	records.put(t, session, moveEnded(native.SideLegacy, true))
	delivery.paths.Ask(testwait.Context(t), session, nil)
	delivery.pathMoved(session)
	standIn.noneBefore(t, second)
}

func TestASessionBackFromAnotherPathCountsNoRestartOfItsConsumer(t *testing.T) {
	t.Parallel()
	const session = "ses_back_uncounted"
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	met := metrics.New()
	delivery := rig.deps.consumers
	delivery.consumerCounts = newSessionConsumerCounts(met)
	records := followMoves(t, rig.sessionConsumerRig)
	rig.relays.setOwned(endlessTerm())
	standIn := startSessionStandIn(t, rig.url, session, answerDone)
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	first, handled := rig.storeEvent(t, contracts.LegacyAgentSubject(session))
	standIn.next(t, first)
	if !delivery.looks.remembers(session) {
		t.Fatal("the listener remembers no consumer of the session before the move")
	}

	records.put(t, session, moveDeletes)
	delivery.askSide(testwait.Context(t), session, nil)
	delivery.handedOver.work.Wait()
	rig.requireNoConsumer(t, session)

	if noted, err := delivery.consumers.NoteStart(testwait.Context(t), session, handled+1); !noted || err != nil {
		t.Fatalf("the note of the place that a move back leaves = %t, %v", noted, err)
	}
	records.put(t, session, moveEnded(native.SideLegacy, true))
	rig.subscribe(t, consumerRegistration(session, "epoch-2"))
	second, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(session))
	standIn.next(t, second)
	for labels, counted := range seriesOf(t, chainMetrics(met)(t), consumerRestartsMetric) {
		if counted != 0 {
			t.Errorf("%s{%s} counted %v of a session that came back from another path, want none", consumerRestartsMetric, labels, counted)
		}
	}
}

func whileTheSideIsNotKnown(t *testing.T, run func(t *testing.T, begin func(records *moveRecords, sessionID string))) {
	t.Helper()
	for name, begin := range map[string]func(*testing.T, *moveRecords, string){
		"each read fails":         func(_ *testing.T, r *moveRecords, _ string) { r.reads.fail.Store(true) },
		"the record says unknown": func(t *testing.T, r *moveRecords, sessionID string) { r.sayUnknown(t, sessionID) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, func(records *moveRecords, sessionID string) { begin(t, records, sessionID) })
		})
	}
}

func (rig *sessionConsumerRig) created(t *testing.T, sessionID string) time.Time {
	t.Helper()
	info, err := rig.consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("the consumer of %s: %v", sessionID, err)
	}
	return info.Created
}

func (rig *sessionConsumerRig) requireSameConsumer(t *testing.T, sessionID string, created time.Time) {
	t.Helper()
	if now := rig.created(t, sessionID); !now.Equal(created) {
		t.Fatalf("the consumer of %s was made at %s, want the one of %s", sessionID, now, created)
	}
}

func TestADeliveryGoesOnOverANewConnectionWhileTheSideIsNotKnown(t *testing.T) {
	t.Parallel()
	const session, lostOnTheCutComesAgainAfter = "ses_connection_made_again", 5 * time.Second
	whileTheSideIsNotKnown(t, func(t *testing.T, begin func(*moveRecords, string)) {
		straight := testnats.URL(t)
		calls := testnats.StartProxy(t, straight)
		rig := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, straight), straight, calls.URL(), nil, nil), calls.URL(), relayPauseFirst, relayPauseMax, nil)
		records := followMoves(t, rig.sessionConsumerRig)
		rig.deps.consumers.consumers.SetAckWait(lostOnTheCutComesAgainAfter)
		rig.relays.setOwned(endlessTerm())
		standIn := startSessionStandIn(t, testnats.URL(t), session, answerDone)
		rig.subscribe(t, consumerRegistration(session, "epoch-1"))
		awaitAcked(t, rig.consumers, session, rig.noneThroughMarker(t, standIn, session).seq)
		awaitPulled(t, rig.consumers, []string{session})
		created := rig.created(t, session)

		begin(records, session)
		asked := records.reads.asked.Load()
		calls.Cut()
		waitFor(t, "the relay to lose its pull", func() bool {
			return len(linesIn(rig.harness.logs.String(), relayPullLost, map[string]any{"session_id": session})) > 0
		})
		calls.Restore()
		rig.noneThroughMarker(t, standIn, session)
		rig.requireSameConsumer(t, session, created)
		if records.reads.asked.Load() == asked {
			t.Fatal("the delivery went on without a question about the session's path, so it shows nothing about a side that is not known")
		}
	})
}

func TestARestartTakesTheConsumerAsItStandsWhileTheSideIsNotKnown(t *testing.T) {
	t.Parallel()
	const session = "ses_relay_not_known"
	whileTheSideIsNotKnown(t, func(t *testing.T, begin func(*moveRecords, string)) {
		rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
		records := followMoves(t, rig.sessionConsumerRig)
		rig.deps.consumers.consumers.SetAckWait(time.Second)
		before := rig.registerInTheMiddleOfADelivery(t, session)
		if before.NumAckPending != 0 {
			t.Fatalf("%d messages await an acknowledgement before the delivery, want none", before.NumAckPending)
		}
		begin(records, session)
		standIn := startSessionStandIn(t, rig.url, session, answerDone)
		rig.relays.setOwned(endlessTerm())
		next, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(session))
		for {
			frame := testwait.Receive(t, "the message that the waiting pull request held", standIn.frames)
			if frame.item.EventID == next.EventID {
				break
			}
		}
		rig.requireSameConsumer(t, session, before.Created)
	})
}

const relayRestartsAfterLoss = "session relay restarts the session's consumer: the stream lost messages that the consumer was past"

func TestALossOfMessagesIsRepairedOnceTheSideIsKnownAgain(t *testing.T) {
	t.Parallel()
	for name, startsKnown := range map[string]bool{"the relay ran before": true, "the relay starts meanwhile": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const session = "ses_loss_while_not_known"
			rig, copies, clk := relayRigOverThreeCopies(t)
			records := followMoves(t, rig.sessionConsumerRig)
			standIn := startSessionStandIn(t, rig.url, session, answerDone)
			rig.subscribe(t, consumerRegistration(session, "epoch-1"))
			handled, seqs := handOverDirectly(t, rig, session, 3)
			awaitAcked(t, rig.consumers, session, seqs[2])
			created := rig.created(t, session)

			copies.NameEnd(seqs[0], 0)
			records.reads.fail.Store(!startsKnown)
			rig.relays.setOwned(endlessTerm())
			clk.awaitQuestionArmed(t)
			records.reads.fail.Store(true)
			copies.StoreLaterFrom(seqs[0])
			copies.NameEnd(seqs[0], testnats.PastServerClocks)
			for range 2 {
				clk.askAgain(t)
				clk.awaitQuestionArmed(t)
			}
			rig.requireSameConsumer(t, session, created)
			if lines := rig.logLines(t, relayRestartsAfterLoss, session); len(lines) != 0 {
				t.Fatalf("the relay restarted %d times while its restart can repair nothing", len(lines))
			}

			records.reads.fail.Store(false)
			records.awaitReadAsOld(t, session)
			clk.askAgain(t)
			requireFrames(t, standIn.receive(t, len(handled)), handled...)
			if rig.created(t, session).Equal(created) {
				t.Fatal("the consumer from before the loss still stands")
			}
			rig.requireOneLogLine(t, "WARN", relayRestartsAfterLoss, session, map[string]any{"delivered": seqs[2]})
		})
	}
}

func TestARepairMakesNoConsumerWhileTheSideIsNotKnown(t *testing.T) {
	t.Parallel()
	const session = "ses_repair_not_known"
	whileTheSideIsNotKnown(t, func(t *testing.T, begin func(*moveRecords, string)) {
		rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
		records := followMoves(t, rig.sessionConsumerRig)
		edge := newEdgeRigServingOn(t, []string{"PRIV"}, rig)
		if answer := edge.subscribeOn(t, session, "none"); answer.Code != http.StatusOK {
			t.Fatalf("the first registration of a session that never moved: %d %s", answer.Code, answer.Body)
		}
		begin(records, session)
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

func TestARepairLeavesASessionWithoutAPlaceToItsNextRegistration(t *testing.T) {
	t.Parallel()
	const session = "ses_repair_without_place"
	rig := newSessionConsumerRig(t)
	records := followMoves(t, rig)
	rig.store(t, contracts.LegacyAgentSubject("ses_another"))
	rig.store(t, contracts.LegacyAgentSubject(session))
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	records.put(t, session, moveEnded(native.SideLegacy, false))
	delivery := rig.deps.consumers
	repair := func() repairResult {
		return delivery.repairRegistered(testwait.Context(t), rig.deps, session, repairFloor{}, repairAfterDelete)
	}
	if made := repair(); !made.confirmed || made.created {
		t.Fatalf("the repair of a consumer that stands = %+v, want it confirmed", made)
	}
	if _, err := delivery.consumers.DeleteHandedOver(testwait.Context(t), session); err != nil {
		t.Fatal(err)
	}
	if made := repair(); made.confirmed || made.created {
		t.Fatalf("the repair = %+v, want no consumer made, since a repair tells the session of no gap", made)
	}
	rig.requireNoConsumer(t, session)
	answer := rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	if answer.Delivery == nil || answer.Delivery.Gap == nil || !*answer.Delivery.Gap || answer.Delivery.ConsumerStart != 1 {
		t.Fatalf("answer %s, want a gap and the consumer at the stream's first message", answer.raw)
	}
}

func TestARepairOfASessionWithoutAPlaceCountsOnlyTheFloorOfItsConsumer(t *testing.T) {
	t.Parallel()
	const session, recordStart, floor = "ses_floor_without_place", uint64(9), uint64(6)
	rig := newSessionConsumerRig(t)
	records := followMoves(t, rig)
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	entry := rig.entry(t, session)
	entry.ConsumerStart = recordStart
	if err := rig.harness.sessions.Put(session, entry); err != nil {
		t.Fatal(err)
	}
	records.put(t, session, moveEnded(native.SideLegacy, false))
	for _, row := range []struct {
		name    string
		read    time.Time
		start   uint64
		noPlace bool
	}{
		{"the floor of the consumer that the record names", entry.ConsumerCreatedAt, floor + 1, false},
		{"the floor of another consumer", entry.ConsumerCreatedAt.Add(-time.Nanosecond), recordStart, true},
	} {
		target, found, err := rig.deps.consumers.registeredTarget(testwait.Context(t), rig.deps, session, repairFloor{seq: floor, created: row.read}, repairAfterDelete)
		if err != nil || found != registeredTargetBuilt {
			t.Fatalf("%s: the repair's target = %v, %v; want it built", row.name, found, err)
		}
		if target.start != row.start || target.noPlace != row.noPlace {
			t.Errorf("%s: start %d, without a place %t; want %d and %t", row.name, target.start, target.noPlace, row.start, row.noPlace)
		}
	}
}

func TestASilentSessionComesBackWhileTheSideIsNotKnown(t *testing.T) {
	t.Parallel()
	const quiet, silence = "ses_silent", 6 * time.Minute
	whileTheSideIsNotKnown(t, func(t *testing.T, begin func(*moveRecords, string)) {
		url, now := testnats.URL(t), &stateClock{at: time.Now().Truncate(time.Second)}
		rig := newSessionConsumerRigAt(t, relayRigClient(t, url), url, now.Now)
		records := followMoves(t, rig)
		rig.subscribe(t, consumerRegistration(quiet, "epoch-1"))
		created := rig.created(t, quiet)
		begin(records, quiet)
		for _, silent := range []time.Duration{silence, session.GoneHorizon} {
			now.advance(silent)
			for range 2 {
				rig.subscribe(t, consumerRegistration(quiet, "epoch-1"))
			}
		}
		now.advance(session.GoneHorizon + time.Second)
		rig.refusedSubscribe(t, consumerRegistration(quiet, "epoch-1")).requireRefused(t, http.StatusServiceUnavailable, "path_unknown")
		rig.requireSameConsumer(t, quiet, created)
	})
}

func TestAConsumerThatFollowsMoreServesWhileTheSideIsNotKnown(t *testing.T) {
	t.Parallel()
	const session = "ses_follows_more"
	rig := newSessionConsumerRig(t)
	records := followMoves(t, rig)
	filter := func() []string {
		info, err := rig.consumers.Info(testwait.Context(t), session)
		if err != nil {
			t.Fatal(err)
		}
		return append(slices.Clone(info.Config.FilterSubjects), info.Config.FilterSubject)
	}
	follow := func(topics ...string) {
		if _, err := rig.deps.consumers.consumers.Ensure(testwait.Context(t), session, sessionConsumerFilter(session, topics), 0); err != nil {
			t.Fatal(err)
		}
	}
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	asked := filter()

	follow(otherTopic)
	records.reads.fail.Store(true)
	for range 2 {
		rig.subscribe(t, consumerRegistration(session, "epoch-2"))
	}
	if !slices.Contains(filter(), otherTopic) {
		t.Fatalf("the filter is %v, want the one that stood, with %s", filter(), otherTopic)
	}
	records.reads.fail.Store(false)
	records.awaitReadAsOld(t, session)
	rig.subscribe(t, consumerRegistration(session, "epoch-2"))
	if !slices.Equal(filter(), asked) {
		t.Fatalf("the filter is %v once the side is known, want %v", filter(), asked)
	}

	rig.subscribe(t, consumerRegistration(session, "epoch-2", otherTopic))
	follow()
	records.reads.fail.Store(true)
	rig.refusedSubscribe(t, consumerRegistration(session, "epoch-3", otherTopic)).requireRefused(t, http.StatusServiceUnavailable, "path_unknown")
}

// The message that the next listener has to relay reaches the pull of the one whose term has just
// ended. The ack wait is an hour, so only that pull's give-back brings the message in time.
func TestAnotherListenerServesOnWhileTheSideIsNotKnown(t *testing.T) {
	t.Parallel()
	const session = "ses_other_listener"
	whileTheSideIsNotKnown(t, func(t *testing.T, begin func(*moveRecords, string)) {
		serves := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
		records := followMoves(t, serves.sessionConsumerRig)
		serves.deps.consumers.consumers.SetAckWait(time.Hour)
		serves.relays.setOwned(endlessTerm())
		standIn := startSessionStandIn(t, serves.url, session, answerDone)
		serves.subscribe(t, consumerRegistration(session, "epoch-1"))
		serves.noneThroughMarker(t, standIn, session)
		created := serves.created(t, session)
		begin(records, session)

		starts := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
		its := followMoves(t, starts.sessionConsumerRig)
		begin(its, session)
		its.follow()
		for range 2 {
			starts.subscribe(t, consumerRegistration(session, "epoch-1"))
		}
		serves.noneThroughMarker(t, standIn, session)

		waitFor(t, "the relay's pull request to wait at the session's consumer", func() bool {
			waiting, _ := consumerCounts(t, serves, session)
			return waiting == 1
		})
		ending, handOver := make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(handOver) })
		t.Cleanup(release)
		hold := sync.OnceFunc(func() {
			close(ending)
			<-handOver
		})
		serves.relays.pastTermBegins = func(string) { hold() }
		serves.relays.handOverBegins = func(string, relayCancelReason) { hold() }
		serves.relays.clearOwned(nil)
		testwait.Receive(t, "the ended relay to come to the end of its pull", ending)
		marker, seq := serves.storeEvent(t, contracts.LegacyAgentSubject(session))
		waitFor(t, "the ended relay's pull to be handed the message", func() bool {
			info, err := serves.consumers.Info(testwait.Context(t), session)
			return err == nil && info.Delivered.Stream >= seq
		})
		release()
		starts.relays.setOwned(endlessTerm())
		standIn.noneBefore(t, marker)
		starts.requireSameConsumer(t, session, created)
	})
}

func TestANewSocketGetsTheNextMessageWhileTheSideIsNotKnown(t *testing.T) {
	t.Parallel()
	const session = "ses_new_socket"
	whileTheSideIsNotKnown(t, func(t *testing.T, begin func(*moveRecords, string)) {
		grant, err := newEdgeGrant("edge-a", []string{relaySocketProject}, metrics.New())
		if err != nil {
			t.Fatal(err)
		}
		serves := newRelayRigUnownedAsWith(t, relayPauseFirst, relayPauseMax, grant)
		records := followMoves(t, serves.sessionConsumerRig)
		serves.relays.setOwned(endlessTerm())
		rig := newRelaySocketReplica(t, serves.url, relaySocketRigConfig{checkEvery: relaySocketTestCheck})
		rig.sockets.delivery = serves.deps.consumers
		serves.subscribe(t, consumerRegistration(session, "epoch-1"))
		created := serves.created(t, session)
		opened := func(token string) *relaySocketClient {
			rig.broker.Says(token, relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketProject))
			socket := rig.openWith(t, session, token)
			socket.subscribeOwn(session)
			item, _ := serves.storeEvent(t, contracts.LegacyAgentSubject(session))
			frame := socket.next(listenerWaitBound(t))
			if got := envelopeOf(t, frame); got.EventID != item.EventID {
				t.Fatalf("the socket got the event %s, want %s", got.EventID, item.EventID)
			}
			answer(socket, frame)
			return socket
		}
		first := opened("access-token-1")
		begin(records, session)
		rig.revoke("access-token-1")
		first.closeCode(listenerWaitBound(t))
		opened("access-token-2")
		serves.requireSameConsumer(t, session, created)
	})
}

func TestHeartbeatsAloneKeepASessionWhileTheSideIsNotKnown(t *testing.T) {
	t.Parallel()
	const beats, between = "ses_heartbeats_alone", 4 * time.Minute
	whileTheSideIsNotKnown(t, func(t *testing.T, begin func(*moveRecords, string)) {
		url, now := testnats.URL(t), &stateClock{}
		rig := relayRigOver(t, newSessionConsumerRigAt(t, relayRigClient(t, url), url, now.Now), url, relayPauseFirst, relayPauseMax, nil)
		delivery := rig.deps.consumers
		delivery.clock = clocktest.WithNow(delivery.clock, now.Now)
		records := followMoves(t, rig.sessionConsumerRig)
		rig.relays.setOwned(endlessTerm())
		standIn := startSessionStandIn(t, url, beats, answerDone)
		rig.subscribe(t, consumerRegistration(beats, "epoch-1"))
		rig.noneThroughMarker(t, standIn, beats)
		created := rig.created(t, beats)

		begin(records, beats)
		asked := records.reads.asked.Load()
		for range session.GoneHorizon/between + 2 {
			now.advance(between)
			rig.subscribe(t, consumerRegistration(beats, "epoch-1"))
		}
		if records.reads.asked.Load() == asked {
			t.Fatal("no heartbeat asked for the session's path, so none came after the listener's trust in its memory")
		}
		newSessionConsumerSweep(nil, delivery, rig.harness.sessions, rig.deps, rig.relays, rig.harness.config.logger).pass(testwait.Context(t))
		rig.noneThroughMarker(t, standIn, beats)
		rig.requireSameConsumer(t, beats, created)
	})
}

func TestAPlaceOutlivesTheRegistrationThatLapsesDuringAMove(t *testing.T) {
	t.Parallel()
	const session = "ses_lapses_on_the_move"
	rig := newSweepRig(t)
	records := followMoves(t, rig.sessionConsumerRig)
	rig.register(t, session)
	waits := rig.store(t, contracts.LegacyAgentSubject(session))
	records.put(t, session, moveOpen)
	rig.refusedSubscribe(t, consumerRegistration(session, "e")).requireRefused(t, http.StatusServiceUnavailable, "path_elsewhere")
	rig.now.advance(sweepLapse)
	rig.sweep.pass(testwait.Context(t))
	rig.requireNoConsumer(t, session)
	if !rig.noted(t, session) {
		t.Fatal("the sweep left no note of the session's place")
	}

	rig.store(t, contracts.LegacyAgentSubject(session))
	records.put(t, session, moveEnded(native.SideLegacy, true))
	answer := rig.subscribe(t, consumerRegistration(session, "e-2"))
	if answer.Delivery == nil || answer.Delivery.ConsumerStart > waits || answer.Delivery.Gap != nil && *answer.Delivery.Gap {
		t.Fatalf("answer %s, want a start at the waiting message %d or before it, and no gap", answer.raw, waits)
	}
}

func (rig *relayRig) subscribeMany(t *testing.T, n int) []string {
	t.Helper()
	sessions := make([]string, n)
	var registering sync.WaitGroup
	turns := make(chan struct{}, 16)
	for i := range sessions {
		sessions[i] = fmt.Sprintf("ses_of_many_%03d", i)
		turns <- struct{}{}
		registering.Go(func() {
			defer func() { <-turns }()
			answer := httptest.NewRecorder()
			rig.mux.ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(sessions[i], "epoch-1"))))
			if answer.Code != http.StatusOK {
				t.Errorf("register %s: %d %s", sessions[i], answer.Code, answer.Body)
			}
		})
	}
	registering.Wait()
	return sessions
}

func TestATermAsksForTheSidesOfAllItsSessionsAtOnce(t *testing.T) {
	t.Parallel()
	rig, _ := newRelayRigUnownedOnFakeClock(t)
	records := followMovesOn(t, rig.sessionConsumerRig, clocktest.New(time.Now()))
	records.look(t)
	sessions := rig.subscribeMany(t, 50)
	for _, session := range sessions {
		rig.storeEvent(t, contracts.LegacyAgentSubject(session))
	}
	all := startSessionStandIn(t, rig.url, "*", answerDone)
	before := records.reads.asked.Load()
	rig.relays.setOwned(endlessTerm())
	all.receive(t, len(sessions))
	if asked := records.reads.asked.Load() - before; asked < 1 || asked > 4 {
		t.Fatalf("the start of the term asked the hub %d times for records of moves, want one look for all sessions", asked)
	}
}

func TestATermServesNoSessionThatMovedBeforeItBegan(t *testing.T) {
	t.Parallel()
	const session = "ses_moved_before_the_term"
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	looks := clocktest.New(time.Now())
	records := followMovesOn(t, rig.sessionConsumerRig, looks)
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	records.look(t)
	standIn := startSessionStandIn(t, rig.url, session, answerDone)
	rig.storeEvent(t, contracts.LegacyAgentSubject(session))
	records.put(t, session, moveEnded(native.SideNative, false))

	released := make(chan struct{})
	records.reads.holdUntil(released)
	rig.relays.setOwned(endlessTerm())
	waits := looks.Now().Add(2 * time.Second)
	waitFor(t, "the relay to wait for the look, or to deliver without it", func() bool {
		return len(standIn.frames) > 0 || slices.ContainsFunc(looks.Armed(), waits.Equal)
	})
	close(released)
	rig.requireNothingDelivered(t, standIn, session)
}

func (rig *relayRig) requireNothingDelivered(t *testing.T, standIn *sessionStandIn, session string) {
	t.Helper()
	ended := make(chan struct{})
	go func() {
		rig.relays.runs.Wait()
		close(ended)
	}()
	waitFor(t, "the relay to end, or to deliver", func() bool {
		select {
		case <-ended:
			return true
		default:
			return len(standIn.frames) > 0
		}
	})
	info, err := rig.consumers.Info(testwait.Context(t), session)
	if err != nil {
		t.Fatal(err)
	}
	if info.Delivered.Consumer != 0 || len(standIn.frames) != 0 {
		t.Fatalf("the consumer delivered %d messages and %d frames reached the session, want none", info.Delivered.Consumer, len(standIn.frames))
	}
}

func TestATermAsksAnewWhereTheSessionsLockComesLate(t *testing.T) {
	t.Parallel()
	const session = "ses_lock_comes_late"
	rig, fake := newRelayRigUnownedOnFakeClock(t)
	records := followMoves(t, rig.sessionConsumerRig)
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	records.look(t)
	standIn := startSessionStandIn(t, rig.url, session, answerDone)
	rig.storeEvent(t, contracts.LegacyAgentSubject(session))
	locks := &rig.deps.consumers.locks
	unlock := locks.lock(session)
	rig.relays.setOwned(endlessTerm())
	waitFor(t, "the relay to wait for the session's lock", func() bool {
		locks.mu.Lock()
		defer locks.mu.Unlock()
		return locks.locks[session].users > 1
	})
	records.put(t, session, moveEnded(native.SideNative, false))
	fake.Advance(sideAnswerHolds + time.Second)
	unlock()
	rig.requireNothingDelivered(t, standIn, session)
}

func (rig *relayRig) registerInTheMiddleOfADelivery(t *testing.T, session string) *jetstream.ConsumerInfo {
	t.Helper()
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	rig.storeEvent(t, contracts.LegacyAgentSubject(session))
	info, err := rig.consumers.Info(testwait.Context(t), session)
	if err != nil {
		t.Fatal(err)
	}
	pull, err := rig.consumers.Pull(testwait.Context(t), session, info.Name, nil)
	if err == nil {
		_, err = pull.Next(testwait.Context(t))
	}
	if err != nil {
		t.Fatalf("take the session's message with no answer: %v", err)
	}
	pull.Stop()
	conn := rig.harness.client.Conn
	if err := conn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+info.Name, conn.NewRespInbox(), []byte(`{"batch":1,"expires":600000000000}`)); err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	return info
}

func TestARestartThatStandsStillAfterItsQuestionMakesNoConsumer(t *testing.T) {
	t.Parallel()
	for _, stands := range []bool{false, true} {
		t.Run(fmt.Sprintf("it stands still: %t", stands), func(t *testing.T) {
			t.Parallel()
			const session = "ses_restart_stands_still"
			rig, fake := newRelayRigUnownedOnFakeClock(t)
			records := followMoves(t, rig.sessionConsumerRig)
			records.put(t, session, moveEnded(native.SideLegacy, true))
			before := rig.registerInTheMiddleOfADelivery(t, session)
			answered := func() {
				records.put(t, session, moveEnded(native.SideNative, false))
				if stands {
					fake.Advance(relayRestartCallBudget())
				}
			}
			records.reads.answered.Store(&answered)
			_, pull, outcome := rig.relays.restart(testwait.Context(t), &relayRun{sessionID: session, resume: make(chan uint64, 1)})
			if pull != nil {
				pull.Stop()
			}
			after, err := rig.consumers.Info(testwait.Context(t), session)
			if err != nil {
				t.Fatal(err)
			}
			if made := !after.Created.Equal(before.Created); made == stands || (pull != nil) == stands {
				t.Fatalf("a consumer was made: %t; the restart pulls: %t (outcome %d); want both %t", made, pull != nil, outcome, !stands)
			}
		})
	}
}

func TestARestartWhoseCreateGotNoAnswerAsksAgain(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name         string
		moves, fails bool
	}{
		{"the session stays", false, false},
		{"it moves", true, false},
		{"it moves while the records cannot be read", true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			const session = "ses_create_unanswered"
			calls := testnats.StartProxy(t, testnats.URL(t))
			fake, creates := clocktest.New(time.Unix(0, 0)), clocktest.New(time.Now())
			consumers := newSessionConsumerRigWithConnections(t, relayRigClient(t, testnats.URL(t)), calls.URL(), calls.URL(), nil, []bus.ConnectOption{bus.WithClock(creates)})
			rig := relayRigOver(t, consumers, calls.URL(), relayPauseFirst, relayPauseMax, nil)
			rig.relays.clock = fake
			records := followMoves(t, rig.sessionConsumerRig)
			consumer := rig.registerInTheMiddleOfADelivery(t, session).Name
			create := calls.Withhold("$JS.API.CONSUMER.CREATE."+bus.Stream+"."+consumer, "")
			run := &relayRun{sessionID: session, resume: make(chan uint64, 1)}
			restart := func() (pulls bool) {
				_, pull, _ := rig.relays.restart(testwait.Context(t), run)
				if pull != nil {
					pull.Stop()
				}
				return pull != nil
			}
			first := make(chan bool, 1)
			go func() { first <- restart() }()
			testwait.Receive(t, "the restart's create to leave the listener", create.Held())
			fake.Advance(relayRestartCallBudget())
			if testwait.Receive(t, "the restart to end", first) {
				t.Fatal("a restart whose create got no answer pulls")
			}
			create.Drop()
			creates.Advance(time.Minute)
			made := rig.deps.consumers.consumers
			if _, err := made.Info(testwait.Context(t), session); !errors.Is(err, bus.ErrSessionConsumerNotFound) || made.CreateUnderWay(session) {
				t.Fatalf("the read of the consumer = %v, want none, and its create to count as lost", err)
			}

			records.reads.fail.Store(c.fails)
			if c.moves {
				records.put(t, session, moveOpen)
			}
			if pulls := restart(); pulls == c.moves {
				t.Fatalf("the next restart pulls: %t, want %t", pulls, !c.moves)
			}
			if c.moves {
				rig.requireNoConsumer(t, session)
			}
			if c.moves && !c.fails {
				waitFor(t, "the note of the restart, which counts only for a while, to give way to one that lasts", func() bool {
					note := rig.note(t, session)
					return note != nil && note.Restart == "" && note.Since.IsZero()
				})
			}
		})
	}
}

func (r *edgeRig) subscribeOn(t *testing.T, session, path string) *httptest.ResponseRecorder {
	t.Helper()
	says := sessionAnswer(session, "outside@example.com", r.caller.JKT())
	says.Projects, says.StoredPath = []string{"PRIV"}, path
	if path != "ended" {
		says.StoredPathPlace = new(int64(0))
	}
	token := "access-token-at-" + path + "-of-" + session
	r.broker.Says(token, says)
	return r.subscribe(t, token, session)
}

func TestATokensWordOnThePathStopsTheDeliveryThatRuns(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	records := followMoves(t, rig.sessionConsumerRig)
	edge := newEdgeRigServingOn(t, []string{"PRIV"}, rig)
	stopped, _ := relayHandOverLines(relayCancelPathElsewhere)
	for _, c := range []struct {
		name, path string
		record     func(*native.Transfer)
	}{
		{"native", "native", nil},
		{"ended", "ended", nil},
		{"ended_after_a_way_back", "ended", moveEnded(native.SideLegacy, true)},
	} {
		session, path := "ses_told_while_served_"+c.name, c.path
		if c.record != nil {
			records.put(t, session, c.record)
		}
		standIn := startSessionStandIn(t, rig.url, session, answerDone)
		if answer := edge.subscribeOn(t, session, "legacy"); answer.Code != http.StatusOK {
			t.Fatalf("%s: registered at legacy: %d %s", c.name, answer.Code, answer.Body)
		}
		served, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(session))
		standIn.noneBefore(t, served)
		if answer := edge.subscribeOn(t, session, path); answer.Code != http.StatusServiceUnavailable || !strings.Contains(answer.Body.String(), `"path_elsewhere"`) {
			t.Fatalf("%s: %d %s, want 503 path_elsewhere", c.name, answer.Code, answer.Body)
		}
		waitFor(t, "the delivery to stop: "+c.name, func() bool {
			return len(linesIn(rig.harness.logs.String(), stopped, map[string]any{"session_id": session, "reason": relayCancelPathElsewhere.String()})) > 0
		})
	}
}

func TestATokensWordOnThePathCountsWhereNoRecordNamesASide(t *testing.T) {
	t.Parallel()
	const install = "install the plugin 9.9.9 or later"
	never, thrice := new(int64(0)), new(int64(3))
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	records := followMoves(t, rig.sessionConsumerRig)
	edge := newEdgeRigServingOn(t, []string{"PRIV"}, rig)
	type answer = ciphertoken.Introspection
	for _, c := range []struct {
		name   string
		record func(*native.Transfer)
		unread bool
		says   answer
		status int
		reason string
	}{
		{"legacy", nil, false, answer{StoredPath: "legacy", StoredPathPlace: never}, http.StatusOK, ""},
		{"none", nil, false, answer{StoredPath: "none", StoredPathPlace: never}, http.StatusOK, ""},
		{"native", nil, false, answer{StoredPath: "native", StoredPathPlace: never}, http.StatusServiceUnavailable, "path_elsewhere"},
		{"too_old", nil, false, answer{StoredPath: "native", PathInstall: install}, http.StatusConflict, "path_too_old"},
		{"ended", nil, false, answer{StoredPath: "ended"}, http.StatusServiceUnavailable, "path_elsewhere"},
		{"ended_for_good", nil, false, answer{StoredPath: "ended", StoredPathPlace: never, PathProblem: "old_path_ended"}, http.StatusConflict, "path_ended"},
		{"ended_after_a_way_back", moveEnded(native.SideLegacy, true), false, answer{StoredPath: "ended", StoredPathPlace: new(int64(1)), PathProblem: "old_path_ended"}, http.StatusConflict, "path_ended"},
		{"unknown", nil, false, answer{StoredPath: "unknown"}, http.StatusServiceUnavailable, "path_unknown"},
		{"old_only", nil, false, answer{StoredPath: "unknown", PathProblem: "try_again", OnlyPath: "legacy"}, http.StatusOK, ""},
		{"try_again", nil, false, answer{StoredPath: "none", PathProblem: "try_again"}, http.StatusServiceUnavailable, "path_unknown"},
		{"no_record", nil, false, answer{StoredPath: "legacy", StoredPathPlace: thrice}, http.StatusServiceUnavailable, "path_unknown"},
		{"back", moveEnded(native.SideLegacy, true), false, answer{StoredPath: "legacy", StoredPathPlace: new(int64(1))}, http.StatusOK, ""},
		{"on_its_way", moveOpen, false, answer{StoredPath: "unknown", PathProblem: "try_again", OnlyPath: "legacy"}, http.StatusServiceUnavailable, "path_elsewhere"},
		{"unread_new", nil, true, answer{StoredPath: "none", StoredPathPlace: never}, http.StatusOK, ""},
		{"unread_no_number", nil, true, answer{StoredPath: "none"}, http.StatusServiceUnavailable, "path_unknown"},
		{"unread_native", nil, true, answer{StoredPath: "native", StoredPathPlace: thrice}, http.StatusServiceUnavailable, "path_unknown"},
	} {
		session, token := "ses_told_"+c.name, "access-token-of-"+c.name
		says := sessionAnswer(session, "outside@example.com", edge.caller.JKT())
		says.Projects = []string{"PRIV"}
		says.StoredPath, says.StoredPathPlace, says.PathProblem = c.says.StoredPath, c.says.StoredPathPlace, c.says.PathProblem
		says.PathInstall, says.OnlyPath = c.says.PathInstall, c.says.OnlyPath
		edge.broker.Says(token, says)
		if c.record != nil {
			records.put(t, session, c.record)
		}
		records.reads.fail.Store(c.unread)
		response := edge.subscribe(t, token, session)
		var refused listenerwire.DeliveryRefusal
		if err := json.Unmarshal(response.Body.Bytes(), &refused); err != nil {
			t.Fatal(err)
		}
		if response.Code != c.status || refused.Reason != c.reason {
			t.Errorf("%s: %d %s, want %d with the reason %q", c.name, response.Code, response.Body, c.status, c.reason)
		}
		if c.reason == "path_unknown" && strings.Contains(refused.Error, "cannot be read") != c.unread {
			t.Errorf("%s: %q, want the record named as what cannot be read only where its read failed", c.name, refused.Error)
		}
		if c.says.PathInstall != "" && !strings.Contains(refused.Error, install) {
			t.Errorf("%s: %q does not say what to install", c.name, refused.Error)
		}
		if c.status == http.StatusOK {
			rig.requireConsumer(t, session)
		} else {
			rig.requireNoConsumer(t, session)
		}
	}
}

func TestAProgramThatAsksForTheOldPathLongAfterItsMoveIsCounted(t *testing.T) {
	t.Parallel()
	const counted = "envoy_session_moves_late_old_path_sessions"
	type program struct {
		session, install string
		status           int
		reason           string
	}
	programs := []program{
		{"ses_late", "", http.StatusServiceUnavailable, "path_elsewhere"},
		{"ses_late_too_old", "install the plugin 9.9.9 or later", http.StatusConflict, "path_too_old"},
	}
	tokenOf := func(p program) string { return "access-token-of-" + p.session }
	for name, listen := range map[string]func(t *testing.T, clk clock.Clock) (*moveRecords, func(t *testing.T, p program) (status int, body string)){
		"with a registration": func(t *testing.T, clk clock.Clock) (*moveRecords, func(t *testing.T, p program) (int, string)) {
			rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			records := followMovesOn(t, rig.sessionConsumerRig, clk)
			edge := newEdgeRigServingOn(t, []string{"PRIV"}, rig)
			for _, p := range programs {
				says := sessionAnswer(p.session, "outside@example.com", edge.caller.JKT())
				says.Projects, says.StoredPath, says.PathInstall = []string{"PRIV"}, "native", p.install
				edge.broker.Says(tokenOf(p), says)
			}
			return records, func(t *testing.T, p program) (int, string) {
				answer := edge.subscribe(t, tokenOf(p), p.session)
				return answer.Code, answer.Body.String()
			}
		},
		"with a web connection": func(t *testing.T, clk clock.Clock) (*moveRecords, func(t *testing.T, p program) (int, string)) {
			rig, registrations := newRelaySocketRig(t), newSessionConsumerRig(t)
			records := followMovesOn(t, registrations, clk)
			rig.sockets.delivery = registrations.deps.consumers
			for _, p := range programs {
				says := relaySocketAnswer(p.session, rig.caller.JKT(), time.Hour, relaySocketProject)
				says.StoredPath, says.PathInstall = "native", p.install
				rig.broker.Says(tokenOf(p), says)
			}
			return records, func(t *testing.T, p program) (int, string) {
				_, response, err := rig.dialAs(t, p.session, rig.upgradeHeader(t, p.session, tokenOf(p)), relaySubprotocol)
				if err == nil || response == nil {
					t.Fatalf("%s opens a web connection on the old path: %v, want a refusal", p.session, err)
				}
				return response.StatusCode, describeUpgrade(response)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(time.Now())
			records, ask := listen(t, clk)
			met := metrics.New()
			serveSessionMoves(met, records.delivery.paths)
			for _, p := range programs {
				records.put(t, p.session, moveEnded(native.SideNative, false))
			}
			for _, step := range []struct {
				later time.Duration
				want  float64
			}{{sessionpath.LateAfter - time.Minute, 0}, {2 * time.Minute, float64(len(programs))}} {
				clk.Advance(step.later)
				for _, p := range programs {
					if status, body := ask(t, p); status != p.status || !strings.Contains(body, `"`+p.reason+`"`) {
						t.Fatalf("%s asks for the old path: %d %s, want %d %s", p.session, status, body, p.status, p.reason)
					}
				}
				if got := seriesOf(t, chainMetrics(met)(t), counted); len(got) != 1 || got[""] != step.want {
					t.Errorf("%v more after the moves ended, %s = %v, want %v", step.later, counted, got, step.want)
				}
			}
		})
	}
}

func TestAStoreOfRecordsThatIsAwayAtTheStartIsReadOnceItIsBack(t *testing.T) {
	t.Parallel()
	const noToken, never, token = "ses_start_without_token", "ses_start_never_moved", "access-token-of-never"
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	looks := clocktest.New(time.Now())
	records := followMovesOn(t, rig.sessionConsumerRig, looks)
	edge := newEdgeRigServingOn(t, []string{"PRIV"}, rig)
	says := sessionAnswer(never, "outside@example.com", edge.caller.JKT())
	says.Projects, says.StoredPath, says.StoredPathPlace = []string{"PRIV"}, "none", new(int64(0))
	edge.broker.Says(token, says)

	records.reads.fail.Store(true)
	records.follow()
	waitFor(t, "a look that fails", func() bool { return records.reads.asked.Load() > 0 })
	rig.refusedSubscribe(t, consumerRegistration(noToken, "epoch-1")).requireRefused(t, http.StatusServiceUnavailable, "path_unknown")
	rig.requireNoConsumer(t, noToken)
	if response := edge.subscribe(t, token, never); response.Code != http.StatusOK {
		t.Fatalf("a session that never moved got %d %s", response.Code, response.Body)
	}
	rig.requireConsumer(t, never)

	records.reads.fail.Store(false)
	looks.AwaitArmedAt(t, "the next look", looks.Now().Add(sessionpath.LookEvery))
	looks.Advance(sessionpath.LookEvery)
	waitFor(t, "the first good look", func() bool { return !records.delivery.paths.Measure().Complete.IsZero() })
	rig.subscribe(t, consumerRegistration(noToken, "epoch-1"))
	rig.requireConsumer(t, noToken)
}

type limitsClock struct {
	clock.Clock
	mu     sync.Mutex
	limits []time.Duration
}

func (c *limitsClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	c.mu.Lock()
	c.limits = append(c.limits, d)
	c.mu.Unlock()
	return c.Clock.WithTimeout(ctx, d)
}

func (c *limitsClock) take() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	limits := c.limits
	c.limits = nil
	return limits
}

func TestARestartAsksASilentStoreOfRecordsOnceAndBriefly(t *testing.T) {
	t.Parallel()
	rig, waits := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax), &limitsClock{Clock: clock.Real()}
	records := followMovesOn(t, rig.sessionConsumerRig, waits)
	sessions := rig.subscribeMany(t, 3)
	waits.take()
	records.reads.fail.Store(true)
	for _, session := range sessions {
		_, pull, _ := rig.relays.restart(testwait.Context(t), &relayRun{sessionID: session, resume: make(chan uint64, 1)})
		if pull == nil {
			t.Fatalf("%s is not served on", session)
		}
		pull.Stop()
	}
	limits, want := waits.take(), []time.Duration{2 * time.Second, 200 * time.Millisecond, 200 * time.Millisecond}
	if !slices.Equal(limits, want) {
		t.Fatalf("the restarts waited for the records for at most %v, want %v", limits, want)
	}
}

func TestWhatATokenSaysOfTheSessionsPathCountsForItsSessionAlone(t *testing.T) {
	t.Parallel()
	place := int64(3)
	caller := ciphertoken.Caller{Session: "ses_own", StoredPath: "unknown", StoredPathPlace: &place, OnlyPath: "legacy", PathProblem: "try_again", PathInstall: "install 9.9.9"}
	asked := askedBy(caller, true, "ses_own")
	want := sessionpath.Told{Path: "unknown", Moved: &place, TryAgain: true, OldOnly: true}
	if asked.told != want || asked.install != caller.PathInstall {
		t.Fatalf("askedBy = %+v, want %+v and the line to install", asked, want)
	}
	for name, other := range map[string]sessionAsked{"another session": askedBy(caller, true, "ses_other"), "no token": askedBy(caller, false, "ses_own")} {
		if other != (sessionAsked{}) {
			t.Fatalf("%s: %+v, want nothing", name, other)
		}
	}
	if refusal := asked.refusal("ses_own", errServedElsewhere); refusal.status != http.StatusConflict || refusal.Error != caller.PathInstall {
		t.Fatalf("a program that is too old hears %d %q, want 409 and the line to install", refusal.status, refusal.Error)
	}
	if refused := asked.refusal("ses_own", &sideNotKnownError{lack: sessionpath.LacksPath}); refused.status != http.StatusServiceUnavailable || refused.Reason != refusal.PathUnknown {
		t.Fatalf("at a side that is not known: %d %s, want 503 %s", refused.status, refused.Reason, refusal.PathUnknown)
	}
}
