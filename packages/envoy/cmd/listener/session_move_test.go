package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/sessionpath"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
	asked atomic.Int64
	wait  atomic.Pointer[func(context.Context)]
}

func (r *moveReads) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	r.asked.Add(1)
	if wait := r.wait.Load(); wait != nil {
		(*wait)(ctx)
	}
	return r.Requester.RequestWithContext(ctx, subject, data)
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

func followMovesOn(t *testing.T, rig *sessionConsumerRig, clk clock.Clock) *moveRecords {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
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
	delivery := rig.deps.consumers
	api := bus.TransferReads(rig.harness.client)
	records := &moveRecords{js: js, delivery: delivery, reads: &moveReads{Requester: api.Requests}}
	api.Requests = records.reads
	delivery.paths = sessionpath.New(sessionpath.Options{API: api, Clock: clk, Logger: delivery.logger.Slog()})
	ctx, cancel := context.WithCancel(context.Background())
	delivery.handedOver.ctx = ctx
	t.Cleanup(func() {
		cancel()
		if records.looks != nil {
			testwait.ReceiveInCleanup(t, "the looks at the records to end", records.looks)
		}
		delivery.handedOver.work.Wait()
	})
	return records
}

func (r *moveRecords) look(t *testing.T) {
	t.Helper()
	r.looks = r.delivery.startFollowingPaths(r.delivery.handedOver.ctx)
	waitFor(t, "the first look at the records of moves", func() bool { return !r.delivery.paths.Measure().Complete.IsZero() })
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

func TestAHeartbeatIsRefusedOnceTheSessionMoves(t *testing.T) {
	t.Parallel()
	const session = "ses_moves_under_heartbeat"
	rig := newSessionConsumerRig(t)
	records := followMoves(t, rig)
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	records.put(t, session, moveOpen)
	rig.deps.consumers.paths.Ask(testwait.Context(t), session, nil)
	rig.refusedSubscribe(t, consumerRegistration(session, "epoch-1")).requireRefused(t, http.StatusServiceUnavailable, "path_elsewhere")
	if _, err := rig.consumers.Info(testwait.Context(t), session); err != nil {
		t.Fatalf("the consumer of a session whose move may still be given up: %v", err)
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

	rig.subscribe(t, consumerRegistration(stands, "epoch-2"))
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
	rig := newSessionConsumerRig(t)
	followMoves(t, rig)
	delivery := rig.deps.consumers
	delivery.paths = sessionpath.New(sessionpath.Options{API: bus.JetStreamAPI{Requests: noAnswer{}}, Clock: clock.Real(), Logger: delivery.logger.Slog()})
	never := int64(0)
	for _, c := range []struct {
		session     string
		knownBefore bool
		want        error
	}{{"ses_unread_new", false, nil}, {"ses_unread_known", true, bus.ErrPlaceUnknown}} {
		_, _, err := delivery.prepareFor(testwait.Context(t), rig.deps, c.session, nil, []string{contracts.LegacyAgentSubject(c.session)}, 0, 0, false,
			sessionAsked{told: sessionpath.Told{Path: "legacy", Moved: &never}, knownBefore: c.knownBefore})
		if !errors.Is(err, c.want) {
			t.Fatalf("%s, known before %t: %v, want %v", c.session, c.knownBefore, err, c.want)
		}
	}
}

type noAnswer struct{}

func (noAnswer) RequestWithContext(context.Context, string, []byte) (*natsgo.Msg, error) {
	return nil, errors.New("no answer")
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
		if _, found, err := rig.deps.consumers.registeredTarget(testwait.Context(t), rig.deps, session, 0, "a test"); err != nil || found != registeredTargetBuilt {
			t.Fatalf("%s before its move: finding %d, %v; want a target", session, found, err)
		}
		write(session)
		if _, found, err := rig.deps.consumers.registeredTarget(testwait.Context(t), rig.deps, session, 0, "a test"); err != nil || found != registeredReadFailed {
			t.Fatalf("%s: finding %d, %v; want no target", session, found, err)
		}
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

func TestAStartThatOnlyTheListenerHoldsIsWrittenDownWhenTheSessionMoves(t *testing.T) {
	t.Parallel()
	const session = "ses_start_held"
	rig := newSessionConsumerRig(t)
	records := followMoves(t, rig)
	rig.store(t, contracts.LegacyAgentSubject(session))
	delivery := rig.deps.consumers
	delivery.keepStart(session, keptCreate{start: 1, cause: "a test"})
	records.put(t, session, moveOpen)
	rig.refusedSubscribe(t, consumerRegistration(session, "epoch-1")).requireRefused(t, http.StatusServiceUnavailable, "path_elsewhere")
	delivery.handedOver.work.Wait()
	if !rig.noted(t, session) {
		t.Fatal("no note of the session's place, want the start that the listener held")
	}
	if kept := delivery.keptStart(session); kept.start != 0 {
		t.Fatalf("the listener still holds the start %d that it wrote down", kept.start)
	}
}

func (rig *sessionConsumerRig) noted(t *testing.T, sessionID string) bool {
	t.Helper()
	_, err := rig.harness.client.LastStoredMessage(testwait.Context(t), bus.SessionResumeSubject(sessionID))
	if err != nil && !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

func TestARelayStopsForAMoveAndStartsAgainAfterTheWayBack(t *testing.T) {
	t.Parallel()
	const session = "ses_relay_moves"
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	records := followMoves(t, rig.sessionConsumerRig)
	records.look(t)
	rig.relays.setOwned(true)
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

func TestARestartTakesTheConsumerAsItStandsWhileTheSideIsNotKnown(t *testing.T) {
	t.Parallel()
	const session = "ses_relay_not_known"
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	records := followMoves(t, rig.sessionConsumerRig)
	records.look(t)
	rig.relays.setOwned(true)
	standIn := startSessionStandIn(t, rig.url, session, answerDone)
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	before, err := rig.consumers.Info(testwait.Context(t), session)
	if err != nil {
		t.Fatal(err)
	}
	records.damage(t, session)
	rig.subscribe(t, consumerRegistration(session, "epoch-2"))
	item, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(session))
	standIn.noneBefore(t, item)
	after, err := rig.consumers.Info(testwait.Context(t), session)
	if err != nil {
		t.Fatal(err)
	}
	if !after.Created.Equal(before.Created) || after.Config.AckWait != before.Config.AckWait {
		t.Fatalf("the consumer is now %+v, was %+v", after.Config, before.Config)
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
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	records := followMoves(t, rig.sessionConsumerRig)
	records.look(t)
	sessions := rig.subscribeMany(t, 500)
	for _, session := range sessions {
		rig.storeEvent(t, contracts.LegacyAgentSubject(session))
	}
	all := startSessionStandIn(t, rig.url, "*", answerDone)
	before := records.reads.asked.Load()
	rig.relays.setOwned(true)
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
	rig.relays.setOwned(true)
	waits := looks.Now().Add(2 * time.Second)
	waitFor(t, "the relay to wait for the look, or to deliver without it", func() bool {
		return len(standIn.frames) > 0 || slices.ContainsFunc(looks.Armed(), waits.Equal)
	})
	close(released)
	stopped, _ := relayHandOverLines(relayCancelPathElsewhere)
	waitFor(t, "the session's relay to stop", func() bool {
		return len(linesIn(rig.harness.logs.String(), stopped, map[string]any{"session_id": session, "reason": relayCancelPathElsewhere.String()})) > 0
	})
	info, err := rig.consumers.Info(testwait.Context(t), session)
	if err != nil {
		t.Fatal(err)
	}
	if info.Delivered.Consumer != 0 || len(standIn.frames) != 0 {
		t.Fatalf("the consumer delivered %d messages and %d frames reached the session, want none", info.Delivered.Consumer, len(standIn.frames))
	}
}

func TestASilentStoreOfRecordsDoesNotSlowEachRestart(t *testing.T) {
	t.Parallel()
	const within = 10 * time.Second
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	records := followMoves(t, rig.sessionConsumerRig)
	sessions := rig.subscribeMany(t, 200)
	records.reads.holdUntil(nil)

	ctx, cancel := context.WithTimeout(testwait.Context(t), within)
	defer cancel()
	var restarting sync.WaitGroup
	var served atomic.Int64
	for _, session := range sessions {
		restarting.Go(func() {
			run := &relayRun{sessionID: session, resume: make(chan uint64, 1)}
			if _, pull, _ := rig.relays.restart(ctx, run); pull != nil {
				served.Add(1)
				pull.Stop()
			}
		})
	}
	restarting.Wait()
	if served := served.Load(); served != int64(len(sessions)) {
		t.Fatalf("%d of %d sessions were served on within %s", served, len(sessions), within)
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
	if refusal := asked.refusal("ses_own", errSideNotKnown); refusal.status != http.StatusServiceUnavailable || refusal.Reason != refusedPathUnknown {
		t.Fatalf("at a side that is not known: %d %s, want 503 %s", refusal.status, refusal.Reason, refusedPathUnknown)
	}
}
