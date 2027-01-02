package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/metrics"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestARegistrationAdoptingALateCreatedConsumerReportsTheFailedCreateAndDeliversAtTheAnsweredStart(t *testing.T) {
	const sessionID = "ses_late_create"
	name, _ := bus.SessionConsumerName(sessionID)
	url := testnats.URL(t)
	createSubject := "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + name
	original := testnats.StartUnansweredRelayOn(t, url, createSubject)
	retries := testnats.StartUnansweredRelayOn(t, original.URL(), createSubject)
	confirmation := testnats.StartUnansweredRelayOn(t, retries.URL(), "$JS.API.CONSUMER.INFO."+bus.Stream+"."+name)
	rig := outcomeRigOver(startUnownedRelayRig(t,
		newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, confirmation.URL(), nil, nil), url, nil))
	fake := rig.fake
	delivery := rig.deps.consumers
	rig.deps.clock, delivery.clock = fake, fake
	landed := make(chan string, 1)
	delivery.afterLand = func(id string) { landed <- id }
	standIn := startSessionStandIn(t, url, sessionID, nil)
	item, fixed := storeAs(t, rig.relayRig, sessionID, "late-create-")
	streamID := rig.streamID(t)
	start := fake.Now()

	release := make(chan struct{})
	var once sync.Once
	letOriginalExecute := func() { once.Do(func() { close(release) }) }
	t.Cleanup(letOriginalExecute)
	original.HoldNext(release)
	retries.PassThenDrop(1, math.MaxInt)
	confirmation.PassThenDrop(1, math.MaxInt)
	answers := make(chan *httptest.ResponseRecorder, 1)
	registerInBackground(rig.sessionConsumerRig, sessionID, answers)
	testwait.Until(t, "the original submitted create request to be retained", func() (int, bool) {
		sent := original.Sent()
		return sent, sent == 1
	})
	fake.AwaitArmedAt(t, "the registration create grace", start.Add(consumerCreateGrace))
	fake.Set(start.Add(consumerCreateGrace))
	answer := decodeSubscribed(t, "the detached registration", testwait.Receive(t, "the detached registration answer", answers))
	requireLateCreateAnswer(t, answer, sessionID, streamID, fixed)
	delivery.createsMu.Lock()
	creating := delivery.creates[sessionID]
	detached := creating != nil && creating.detached && creating.start.StartSeq == fixed
	delivery.createsMu.Unlock()
	if !detached {
		t.Fatal("the registration answered without its fixed-start create still detached and in flight")
	}
	if !creating.ends.Equal(start.Add(delivery.createBound())) {
		t.Fatalf("create ends at %s, want the unchanged bound ending at %s", creating.ends, start.Add(delivery.createBound()))
	}
	if entry := rig.entry(t, sessionID); entry.ConsumerStart != fixed {
		t.Fatalf("stored registration starts at %d, want answered start %d", entry.ConsumerStart, fixed)
	}
	if retries.Sent() != 1 || confirmation.Sent() != 1 {
		t.Fatalf("before the send bound, create requests=%d consumer reads=%d; want one original create and one initial planning read", retries.Sent(), confirmation.Sent())
	}

	rig.relays.setOwned(endlessTerm())
	rig.awaitRelay(t, sessionID, "have a run while the create is in flight", func(view relayView) bool { return view.owner != "" })
	ended := rig.ownerOf(t, sessionID)
	awaitEnded(t, ended)
	sendEnd := creating.ends.Add(-consumerCreateInfoShare)
	fake.AwaitArmedAt(t, "the detached create send deadline", sendEnd)
	fake.AwaitArmedAt(t, "the detached create total deadline", creating.ends)
	fake.Set(sendEnd)
	testwait.Until(t, "the confirmation read after the initial planning read to be withheld", func() (int, bool) {
		sent := confirmation.Sent()
		return sent, sent == 2
	})
	rig.requireNoConsumer(t, sessionID)
	consumerMade := make(chan struct{})
	letRelayRead := sync.OnceFunc(func() { close(consumerMade) })
	t.Cleanup(letRelayRead)
	confirmation.HoldNext(consumerMade)
	fake.Set(creating.ends)
	testwait.Receive(t, "the detached create to record its send and confirmation failure", creating.done)
	if got := testwait.Receive(t, "the failed detached landing to return", landed); got != sessionID {
		t.Fatalf("landing returned for %s, want %s", got, sessionID)
	}
	if !errors.Is(creating.err, context.DeadlineExceeded) || !creating.unconfirmed {
		t.Fatalf("create ended with error=%v unconfirmed=%t, want an unconfirmed deadline error", creating.err, creating.unconfirmed)
	}
	if delivery.inFlight(sessionID) != nil {
		t.Fatal("the failed detached create is still in flight after its landing returned")
	}
	cause := context.DeadlineExceeded.Error()
	delivery.createsMu.Lock()
	failure := delivery.createFailures[sessionID]
	delivery.createsMu.Unlock()
	if failure.start != fixed || failure.cause != cause {
		t.Fatalf("failed create kept %+v, want answered start %d and cause %q", failure, fixed, cause)
	}
	if promised := rig.entry(t, sessionID).PromisedStart(); promised != fixed {
		t.Fatalf("the session's record promises the start %d after the failed create, want the answered start %d", promised, fixed)
	}
	if original.Sent() != 1 || retries.Sent() != 1 {
		t.Fatalf("after the failed landing, retained creates=%d submitted creates=%d; want 1, 1", original.Sent(), retries.Sent())
	}
	rig.requireNoConsumer(t, sessionID)
	letOriginalExecute()
	made := testwait.Until(t, "the server to expose the originally submitted consumer", func() (*jetstream.ConsumerInfo, bool) {
		info, err := rig.consumers.Info(testwait.Context(t), sessionID)
		if errors.Is(err, bus.ErrSessionConsumerNotFound) {
			return nil, false
		}
		if err != nil {
			t.Fatalf("independently read the server consumer: %v", err)
		}
		return info, true
	})
	if made.Stream != bus.Stream || made.Name != name || made.Config.Durable != name || made.Created.IsZero() ||
		made.Config.DeliverPolicy != jetstream.DeliverByStartSequencePolicy || made.Config.OptStartSeq != fixed {
		t.Fatalf("the original create made %+v with configuration %+v, want %s on %s at answered start %d", made, made.Config, name, bus.Stream, fixed)
	}
	letRelayRead()
	requireUnchanged := func() {
		t.Helper()
		after, err := rig.consumers.Info(testwait.Context(t), sessionID)
		if err != nil {
			t.Fatalf("read the consumer after registration: %v", err)
		}
		if after.Stream != made.Stream || after.Name != made.Name || !after.Created.Equal(made.Created) || !reflect.DeepEqual(after.Config, made.Config) {
			t.Fatalf("registration replaced or reconfigured the consumer: before=%s/%s config=%+v after=%s/%s config=%+v", made.Name, made.Created, made.Config, after.Name, after.Created, after.Config)
		}
		if original.Sent() != 1 || retries.Sent() != 1 {
			t.Fatalf("retained creates=%d submitted creates=%d, want only the original request at both gates", original.Sent(), retries.Sent())
		}
	}

	again := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	requireLateCreateAnswer(t, again, sessionID, streamID, fixed)
	requireAnsweredCreateFailureWarning(t, "the registration adopting the late-created consumer", again.Warnings, sessionID, cause, fixed)
	requireUnchanged()

	frames := standIn.receive(t, 1)
	requireFrames(t, frames, item)
	frame := frames[0]
	if frame.seq != fixed {
		t.Fatalf("the session received stream sequence %d, want answered start %d", frame.seq, fixed)
	}
	standIn.reply(frame, bus.RelayReplyReceived)
	awaitCounts(t, rig.met, outcomeCounts{handoverReceiptsMetric: 1, openReceiptsMetric: 1, outcomeSeries(outcomeDone): 0})
	standIn.reply(frame, bus.RelayReplyDone)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 1, openReceiptsMetric: 0, awaitingReceiptMetric: 0})
	awaitAcked(t, rig.consumers, sessionID, fixed)
	requireUnchanged()

	clean := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	requireLateCreateAnswer(t, clean, sessionID, streamID, fixed)
	if len(clean.Warnings) != 0 {
		t.Fatalf("the subsequent clean registration warned %q, want no repeated create failure", clean.Warnings)
	}
	requireUnchanged()
}

// longestEndReread is the longest pause between two reads of the stream's end (internal/bus).
const longestEndReread = 200 * time.Millisecond

type unansweredCreateRig struct {
	*relayRig
	fake, grant   *clocktest.Fake
	met           *metrics.Registry
	create, looks *testnats.UnansweredRelay
	standIn       *sessionStandIn
	sessionID     string
	item          contracts.Envelope
	answer        subscribeAnswer
	began, unsent time.Time
	reads         int
	let           func()
	release       chan struct{}
	landed        chan string
	clientGone    bool
}

type goneClient struct{ *httptest.ResponseRecorder }

func (goneClient) Write([]byte) (int, error) {
	return 0, errors.New("the client closed its connection")
}

func startUnansweredCreate(t *testing.T, sessionID string, prepares ...func(*sessionConsumerRig)) *unansweredCreateRig {
	t.Helper()
	r := newUnansweredCreateRig(t, sessionID)
	for _, prepare := range prepares {
		prepare(r.sessionConsumerRig)
	}
	r.relays.setOwned(endlessTerm())
	r.answer = decodeSubscribed(t, "the registration whose create is slow", r.registerUnanswered(testwait.Context(t), t, consumerRegistration(sessionID, "epoch-1")))
	return r
}

func newUnansweredCreateRig(t *testing.T, sessionID string) *unansweredCreateRig {
	t.Helper()
	name, url := fixedConsumerName(t, sessionID), testnats.URL(t)
	create := testnats.StartUnansweredRelayOn(t, url, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+name)
	looks := testnats.StartUnansweredRelayOn(t, create.URL(), "$JS.API.CONSUMER.INFO."+bus.Stream+"."+name)
	fake := clocktest.New(time.Now())
	rig := startUnownedRelayRig(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, looks.URL(), nil, []bus.ConnectOption{bus.WithClock(fake)}), url, nil)
	delivery := rig.deps.consumers
	rig.deps.clock, delivery.clock, rig.relays.clock = fake, fake, fake
	met, grant := metrics.New(), clocktest.New(time.Now())
	delivery.consumerCounts, delivery.now = newSessionConsumerCounts(met), grant.Now
	landed := make(chan string, 1)
	delivery.afterLand = func(id string) { landed <- id }
	release := make(chan struct{})
	r := &unansweredCreateRig{relayRig: rig, fake: fake, grant: grant, met: met, create: create, looks: looks, sessionID: sessionID,
		let: sync.OnceFunc(func() { close(release) }), release: release, landed: landed}
	t.Cleanup(r.let)
	r.standIn = startSessionStandIn(t, url, sessionID, answerDone)
	r.item, _ = storeAs(t, rig, sessionID, "slow-create-")
	return r
}

func (r *unansweredCreateRig) registerUnanswered(ctx context.Context, t *testing.T, registration string) *httptest.ResponseRecorder {
	t.Helper()
	r.create.HoldNext(r.release)
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		var client http.ResponseWriter = recorder
		if r.clientGone {
			client = goneClient{recorder}
		}
		r.mux.ServeHTTP(client, postJSON("/v1/interests/subscribe", registration).WithContext(ctx))
		answers <- recorder
	}()
	testwait.Until(t, "the create of "+r.sessionID+" to be sent", func() (int, bool) {
		sent := r.create.Sent()
		if sent == 0 {
			r.fake.AdvanceWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
				if len(armed) == 0 || armed[0].Sub(now) > longestEndReread {
					return now, false
				}
				return armed[0], true
			})
		}
		return sent, sent == 1
	})
	r.began = r.fake.Now()
	r.unsent = r.began.Add(r.deps.consumers.createBound() - consumerCreateInfoShare)
	r.fake.AwaitArmedAt(t, "the registration's grace for its create", r.began.Add(consumerCreateGrace))
	r.fake.Set(r.began.Add(consumerCreateGrace))
	answer := testwait.Receive(t, "the registration's answer", answers)
	r.fake.AwaitArmedAt(t, "the end of the create's send", r.unsent)
	r.fake.Set(r.unsent)
	testwait.Receive(t, "the landing of the create that brought no answer", r.landed)
	r.reads = r.looks.Sent()
	return answer
}

func (r *unansweredCreateRig) lookUntilLost(t *testing.T) time.Time {
	t.Helper()
	lost, wait := r.began.Add(time.Minute), firstCreateLook(r.sessionID)
	at := r.unsent.Add(wait)
	for ; at.Before(lost); at = at.Add(wait) {
		r.fake.AwaitArmedAt(t, "a look while the server can still make the consumer", at)
		r.fake.Set(at)
		wait = nextConsumerLook(wait)
	}
	r.fake.AwaitArmedAt(t, "the first look that can find the create lost", at)
	r.requireOneCreate(t)
	return at
}

func (r *unansweredCreateRig) awaitMade(t *testing.T) {
	t.Helper()
	r.let()
	testwait.Until(t, "the server to have made the consumer of "+r.sessionID, func() (string, bool) {
		_, err := r.consumers.Info(testwait.Context(t), r.sessionID)
		return fmt.Sprint(err), err == nil
	})
}

func (r *unansweredCreateRig) requireOneCreate(t *testing.T) {
	t.Helper()
	if sent := r.create.Sent(); sent != 1 {
		t.Fatalf("%d creates of the consumer of %s were sent, want one", sent, r.sessionID)
	}
}

func TestARelayFindsTheConsumerThatTheServerMadeAfterTheCreatesBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		sessionID     string
		after, within time.Duration
	}{
		{"ses_made_after_10", 10 * time.Second, 5 * time.Second},
		{"ses_made_after_42", 42 * time.Second, relayRetryMax},
	} {
		t.Run(fmt.Sprintf("made %s after its create was sent", row.after), func(t *testing.T) {
			t.Parallel()
			r := startUnansweredCreate(t, row.sessionID)
			made, looks := r.began.Add(row.after), 0
			wait := firstCreateLook(r.sessionID)
			at := r.unsent.Add(wait)
			for ; at.Before(made); at = at.Add(wait) {
				r.fake.AwaitArmedAt(t, fmt.Sprintf("look %d for the consumer", looks+1), at)
				r.fake.Set(at)
				looks++
				wait = nextConsumerLook(wait)
			}
			r.fake.AwaitArmedAt(t, "the look that follows the create's landing", at)
			if sent := r.looks.Sent() - r.reads; sent != looks || looks == 0 {
				t.Fatalf("the relay read the consumer %d times in %d looks before the server made it, want one read a look and at least one", sent, looks)
			}
			r.fake.Set(made)
			r.awaitMade(t)
			if late := at.Sub(made); late > row.within {
				t.Errorf("the relay looks again %s after the server made the consumer, want within %s", late, row.within)
			}
			r.fake.Set(at)
			requireFrames(t, r.standIn.receive(t, 1), r.item)
			r.requireOneCreate(t)
			requireCounts(t, r.met, outcomeCounts{
				consumerRestartsMetric + `{reason="lost"}`: 0, consumerRestartsMetric + `{reason="other"}`: 0,
				consumerMissingMetric: 1, sessionsWithoutConsumerMetric: 0,
			})
		})
	}
}

func warnsStarting(warning string) bool { return strings.Contains(warning, "is still starting") }

func TestARegistrationWhileTheServerStillMakesTheConsumerSendsNoSecondCreate(t *testing.T) {
	t.Parallel()
	r := startUnansweredCreate(t, "ses_registered_while_starting")
	start := r.answer.Delivery.ConsumerStart

	again := r.subscribe(t, consumerRegistration(r.sessionID, "epoch-1"))
	requireLateCreateAnswer(t, again, r.sessionID, r.streamID(t), start)
	if !slices.ContainsFunc(again.Warnings, warnsStarting) {
		t.Errorf("the registration while the server makes the consumer warned %q, want that the consumer is still starting", again.Warnings)
	}
	r.requireOneCreate(t)

	r.awaitMade(t)
	adopted := r.subscribe(t, consumerRegistration(r.sessionID, "epoch-1"))
	requireLateCreateAnswer(t, adopted, r.sessionID, r.streamID(t), start)
	if slices.ContainsFunc(adopted.Warnings, warnsStarting) {
		t.Errorf("the registration that found the consumer warned %q", adopted.Warnings)
	}
	requireFrames(t, r.standIn.receive(t, 1), r.item)
	r.requireOneCreate(t)
}

func TestARelaySendsALostCreateAgainAtTheStartThatTheSessionWasTold(t *testing.T) {
	t.Parallel()
	r := startUnansweredCreate(t, "ses_create_lost")
	at := r.lookUntilLost(t)
	r.fake.Set(at)
	testwait.Until(t, "the relay to send the lost create again", func() (int, bool) {
		sent := r.create.Sent()
		return sent, sent > 1
	})
	requireFrames(t, r.standIn.receive(t, 1), r.item)
	requireCounts(t, r.met, outcomeCounts{
		consumerRestartsMetric + `{reason="lost"}`: 1, consumerRestartsMetric + `{reason="other"}`: 0,
		consumerMissingMetric: 1, sessionsWithoutConsumerMetric: 0,
	})
	if sent := r.create.Sent(); sent != 2 {
		t.Errorf("%d creates of the consumer were sent, want the lost one and one more", sent)
	}
	info, err := r.consumers.Info(testwait.Context(t), r.sessionID)
	if err != nil {
		t.Fatalf("read the consumer that the relay made: %v", err)
	}
	if told := r.answer.Delivery.ConsumerStart; info.Config.OptStartSeq != told {
		t.Errorf("the relay made the consumer at %d, want %d, the start that the session was told", info.Config.OptStartSeq, told)
	}
}

func TestALostCreateAfterALossTellsTheSessionOfTheGapOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sessionID                         string
		confirms, confirmed, refuse, clientGone bool
		answerTells, frameTells                 bool
	}{
		{name: "the session's record tells a client that confirms gaps", sessionID: "ses_gap_by_record", confirms: true, frameTells: true},
		{name: "the answer tells a client that confirmed the same front before", sessionID: "ses_gap_by_answer", confirms: true, confirmed: true, answerTells: true},
		{name: "the answer tells a client that confirms no gap", sessionID: "ses_gap_unconfirmed", answerTells: true},
		{name: "the next consumer's start tells a client whose registration was refused", sessionID: "ses_gap_refused", confirms: true, refuse: true, frameTells: true},
		{name: "the next consumer's start tells a client that confirms no gap and whose answer did not leave", sessionID: "ses_gap_unsent", clientGone: true, frameTells: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newUnansweredCreateRig(t, row.sessionID)
			r.serve(openKnownSessionsOn(t, r.harness.client.Conn, time.Now))
			r.subscribe(t, gapRegistration(t, r.sessionID, "epoch-1", row.confirms, nil))
			if err := r.harness.client.JS().DeleteConsumer(bus.Stream, fixedConsumerName(t, r.sessionID)); err != nil {
				t.Fatalf("delete the consumer of %s: %v", r.sessionID, err)
			}
			streamID := r.streamID(t)
			first, last := r.streamSeqs(t)
			front, past := session.ExpiryKey{StreamID: session.FrontKeyStream(streamID), Sequence: max(first, 2) - 1}, last+2
			if row.confirmed {
				confirmBefore(t, r.relayRig, r.sessionID, front)
			}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			if row.refuse {
				r.deps.consumers.beforeAnswer = cancel
			}
			r.clientGone = row.clientGone

			answered := r.registerUnanswered(ctx, t, gapRegistration(t, r.sessionID, "epoch-2", row.confirms, &listenerwire.SubscribeResume{StreamID: streamID, Seq: &past}))
			switch {
			case row.refuse:
				if answered.Code == http.StatusOK {
					t.Fatalf("control: the registration whose record could not be written answered 200 %s, want a refusal", answered.Body)
				}
			case row.clientGone:
				if answered.Code != http.StatusOK || answered.Body.Len() > 0 {
					t.Fatalf("control: the registration whose client has gone answered %d %s, want an accepted one that sent nothing", answered.Code, answered.Body)
				}
			default:
				requireAnswerGap(t, decodeSubscribed(t, "the registration past the stream's end", answered), row.answerTells)
			}
			if start, underWay := r.deps.consumers.consumers.StartUnderWay(r.sessionID); !underWay || !start.Clamped {
				t.Fatalf("control: the create under way is %+v, %t; want one that starts after a loss", start, underWay)
			}
			for range 3 {
				r.store(t, contracts.LegacyAgentSubject(r.sessionID+"_bystander"))
			}
			r.relays.setOwned(endlessTerm())
			r.fake.Set(r.lookUntilLost(t))

			frames := r.standIn.receive(t, 1)
			requireFrames(t, frames, r.item)
			next := func() {
				item, _ := r.storeEvent(t, contracts.LegacyAgentSubject(r.sessionID))
				came := r.standIn.receive(t, 1)
				requireFrames(t, came, item)
				frames = append(frames, came...)
			}
			for row.frameTells && len(frames) < 100 && len(gapKeys(t, frames)) == 0 {
				next()
			}
			next()
			var want []session.ExpiryKey
			switch {
			case row.frameTells && row.confirms:
				want = []session.ExpiryKey{front}
			case row.frameTells:
				want = []session.ExpiryKey{{}}
			}
			if told := gapKeys(t, frames); !slices.Equal(told, want) {
				t.Fatalf("%d frames tell %s of the gaps %v, want %v", len(frames), r.sessionID, told, want)
			}
		})
	}
}

func gapRegistration(t *testing.T, sessionID, epoch string, confirms bool, resume *listenerwire.SubscribeResume) string {
	t.Helper()
	registration, err := json.Marshal(listenerwire.SubscribeRequest{SessionID: sessionID, SelfSubscribed: true, Topics: []string{},
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: epoch, ConfirmsGap: confirms, Resume: resume}})
	if err != nil {
		t.Fatalf("encode the registration of %s: %v", sessionID, err)
	}
	return string(registration)
}

func gapKeys(t *testing.T, frames []relayedFrame) (keys []session.ExpiryKey) {
	t.Helper()
	for _, frame := range frames {
		header := frame.msg.Header
		if header.Get(bus.RelayHeaderGap) != "true" {
			continue
		}
		key := session.ExpiryKey{StreamID: header.Get(bus.RelayHeaderGapStreamID)}
		if seq := header.Get(bus.RelayHeaderGapStreamSeq); seq != "" {
			var err error
			if key.Sequence, err = strconv.ParseUint(seq, 10, 64); err != nil {
				t.Fatalf("the gap of stream sequence %d names the sequence %q: %v", frame.seq, seq, err)
			}
		}
		keys = append(keys, key)
	}
	return keys
}

func TestARelayMakesALaterConsumerOfAnotherCallAgainAtTheStartThatTheSessionWasTold(t *testing.T) {
	t.Parallel()
	r := startUnansweredCreate(t, "ses_create_lost_beside_another")
	told, ctx := r.answer.Delivery.ConsumerStart, testwait.Context(t)
	afterIt, later := storeAs(t, r.relayRig, r.sessionID, "another-create-")
	standing, err := r.consumers.Ensure(ctx, r.sessionID, []string{contracts.LegacyAgentSubject(r.sessionID)}, later)
	if err != nil || standing.StartSeq != later {
		t.Fatalf("make the consumer of %s at %d as another call: %+v, %v", r.sessionID, later, standing, err)
	}
	awaitSessionConsumerStored(t, r.harness.client.Conn, r.sessionID)
	at := r.lookUntilLost(t)
	if info, err := r.consumers.Info(ctx, r.sessionID); err != nil || !info.Created.Equal(standing.CreatedAt) {
		t.Fatalf("the other call's consumer of %s reads %+v, %v while the create can still be made, want it untouched", r.sessionID, info, err)
	}
	r.fake.Set(at)
	testwait.Until(t, "the relay to make the consumer again", func() (int, bool) {
		sent := r.create.Sent()
		return sent, sent > 1
	})
	requireFrames(t, r.standIn.receive(t, 2), r.item, afterIt)
	if start := r.startSeq(t, r.sessionID); start != told {
		t.Errorf("the consumer of %s starts at %d, want %d, the start that the session was told", r.sessionID, start, told)
	}
}

func TestASessionThatAsksForAnEarlierStartWhileItsCreateIsUnderWayGetsIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sessionID string
		relayed         bool
	}{
		{name: "its relay finds the consumer", sessionID: "ses_earlier_relayed", relayed: true},
		{name: "its next registration finds the consumer", sessionID: "ses_earlier_registered"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			sessionID, url := row.sessionID, testnats.URL(t)
			create := testnats.StartUnansweredRelayOn(t, url, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+fixedConsumerName(t, sessionID))
			rig := startUnownedRelayRig(t, newSessionConsumerRigWithConnectionsAt(t, relayRigClient(t, url), url, create.URL(), nil, nil, time.Now), url, nil)
			fake := clocktest.New(time.Now())
			rig.deps.clock, rig.deps.consumers.clock = fake, fake
			rig.relays.clock = clocktest.WithNow(clocktest.New(time.Unix(0, 0)), time.Now)
			subject, streamID, ctx := contracts.LegacyAgentSubject(sessionID), rig.streamID(t), testwait.Context(t)
			rig.store(t, contracts.LegacyAgentSubject(sessionID+"_bystander"))
			asked, later := rig.store(t, subject), rig.store(t, subject)
			create.Arm(1)
			answers := make(chan *httptest.ResponseRecorder, 1)
			subscribeInBackground(rig.sessionConsumerRig, consumerResumeRegistration(sessionID, "epoch-1", streamID, asked), answers)
			testwait.Until(t, "the registration's create to be sent", func() (int, bool) {
				sent := create.Sent()
				return sent, sent == 1
			})
			create.Drop()
			first := decodeSubscribed(t, "the registration whose create was cut off", testwait.Receive(t, "the registration's answer", answers))
			requireLateCreateAnswer(t, first, sessionID, streamID, later)

			again := rig.subscribe(t, consumerResumeRegistration(sessionID, "epoch-2", streamID, asked-1))
			requireLateCreateAnswer(t, again, sessionID, streamID, asked)
			if !rig.deps.consumers.consumers.CreateUnderWay(sessionID) {
				t.Fatalf("control: the create of %s is no longer under way", sessionID)
			}
			if floor, starting := rig.relays.expiryStartFloor(sessionID, streamID); !starting || floor != asked-1 {
				t.Errorf("the walk takes floor %d for %s, starting: %t; want %d, the sequence before the start that the session was told", floor, sessionID, starting, asked-1)
			}
			if _, err := rig.consumers.Ensure(ctx, sessionID, []string{subject}, later); err != nil {
				t.Fatalf("make the consumer of %s, as the server does late: %v", sessionID, err)
			}
			awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)

			if row.relayed {
				run := &relayRun{sessionID: sessionID, resume: make(chan uint64, 1)}
				if _, pull, outcome := rig.relays.restart(ctx, run); pull != nil || outcome != relayMissing {
					t.Fatalf("control: the relay's first look = %v, pulling: %t; want it to look again", outcome, pull != nil)
				}
				_, pull, outcome := rig.relays.restart(ctx, run)
				if pull == nil {
					t.Fatalf("the relay's restart that finds the consumer of %s ended %v with no pull", sessionID, outcome)
				}
				pull.Stop()
			} else {
				rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
			}
			if start := rig.startSeq(t, sessionID); start != asked {
				t.Fatalf("the consumer of %s starts at %d, want %d, the start that the session asked for when it returned", sessionID, start, asked)
			}
			rig.awaitHeld(t, sessionID, 2)
		})
	}
}

type cutOffCreate struct {
	*relayRig
	sessionID, streamID string
	asked, later        uint64
	answer              subscribeAnswer
	met                 *metrics.Registry
}

func startCutOffCreate(t *testing.T, sessionID string, asksLater bool, whileSent func(c *cutOffCreate)) *cutOffCreate {
	t.Helper()
	url, subject := testnats.URL(t), contracts.LegacyAgentSubject(sessionID)
	create := testnats.StartUnansweredRelayOn(t, url, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+fixedConsumerName(t, sessionID))
	consumers, met := newSessionConsumerRigWithConnectionsAt(t, relayRigClient(t, url), url, create.URL(), nil, nil, time.Now), metrics.New()
	consumers.deps.consumers.consumerCounts = newSessionConsumerCounts(met)
	rig := startUnownedRelayRig(t, consumers, url, nil)
	rig.relays.looksAsHolder()
	fake := clocktest.New(time.Now())
	rig.deps.clock, rig.deps.consumers.clock = fake, fake
	rig.relays.clock = clocktest.WithNow(clocktest.New(time.Unix(0, 0)), time.Now)
	c := &cutOffCreate{relayRig: rig, sessionID: sessionID, streamID: rig.streamID(t), met: met}
	rig.store(t, contracts.LegacyAgentSubject(sessionID+"_bystander"))
	c.asked, c.later = rig.store(t, subject), rig.store(t, subject)
	resume := c.asked - 1
	if asksLater {
		resume = c.asked
	}
	create.Arm(1)
	answers := make(chan *httptest.ResponseRecorder, 1)
	subscribeInBackground(rig.sessionConsumerRig, consumerResumeRegistration(sessionID, "epoch-1", c.streamID, resume), answers)
	testwait.Until(t, "the registration's create to be sent", func() (int, bool) {
		sent := create.Sent()
		return sent, sent == 1
	})
	if whileSent != nil {
		whileSent(c)
	}
	create.Drop()
	c.answer = decodeSubscribed(t, "the registration whose create was cut off", testwait.Receive(t, "the registration's answer", answers))
	requireLateCreateAnswer(t, c.answer, sessionID, c.streamID, resume+1)
	return c
}

func (c *cutOffCreate) makeAt(t *testing.T, start uint64) {
	t.Helper()
	made, err := c.consumers.Ensure(testwait.Context(t), c.sessionID, []string{contracts.LegacyAgentSubject(c.sessionID)}, start)
	if err != nil || !made.Created || made.StartSeq != start {
		t.Fatalf("make the consumer of %s at %d: %+v, %v", c.sessionID, start, made, err)
	}
	awaitSessionConsumerStored(t, c.harness.client.Conn, c.sessionID)
}

func TestASessionThatAsksForAnEarlierStartOnceItsLateConsumerStandsGetsIt(t *testing.T) {
	t.Parallel()
	c := startCutOffCreate(t, "ses_earlier_once_made", true, nil)
	c.makeAt(t, c.later)

	again := c.subscribe(t, consumerResumeRegistration(c.sessionID, "epoch-2", c.streamID, c.asked-1))
	requireLateCreateAnswer(t, again, c.sessionID, c.streamID, c.asked)
	if start := c.startSeq(t, c.sessionID); start != c.asked {
		t.Errorf("the consumer of %s starts at %d, want %d, the start that the session asked for", c.sessionID, start, c.asked)
	}
	requireCounts(t, c.met, outcomeCounts{consumerRestartsMetric + `{reason="repair"}`: 1, consumerRestartsMetric + `{reason="lost"}`: 0})
}

func TestASessionUsesAnEarlierConsumerOfAnotherCallWhileItsOwnCreateIsUnderWay(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sessionID string
		relayed         bool
	}{
		{name: "its relay finds the consumer", sessionID: "ses_other_call_relayed", relayed: true},
		{name: "its next registration finds the consumer", sessionID: "ses_other_call_registered"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := startCutOffCreate(t, row.sessionID, true, nil)
			c.makeAt(t, c.asked)
			if row.relayed {
				run, ctx := &relayRun{sessionID: c.sessionID, resume: make(chan uint64, 1)}, testwait.Context(t)
				if _, pull, outcome := c.relays.restart(ctx, run); pull != nil || outcome != relayMissing {
					t.Fatalf("control: the relay's first look = %v, pulling: %t; want it to look again", outcome, pull != nil)
				}
				_, pull, outcome := c.relays.restart(ctx, run)
				if pull == nil {
					t.Fatalf("the relay's restart that finds the consumer of %s ended %v with no pull", c.sessionID, outcome)
				}
				pull.Stop()
			} else {
				next := c.subscribe(t, consumerRegistration(c.sessionID, "epoch-1"))
				requireLateCreateAnswer(t, next, c.sessionID, c.streamID, c.asked)
				if slices.ContainsFunc(next.Warnings, warnsStarting) {
					t.Errorf("the registration that found the consumer of %s warned %q", c.sessionID, next.Warnings)
				}
			}
			if !c.deps.consumers.consumers.CreateUnderWay(c.sessionID) {
				t.Errorf("the other call's consumer settled the create of %s, which the server can still make", c.sessionID)
			}
		})
	}
}

func TestARegistrationServedByAnotherCallsConsumerTellsItsGapWhileItsOwnCreateIsUnderWay(t *testing.T) {
	t.Parallel()
	c := startCutOffCreate(t, "ses_other_call_gap", true, nil)
	c.makeAt(t, c.asked)
	c.serve(openKnownSessionsOn(t, c.harness.client.Conn, time.Now))
	register := func(delivery listenerwire.SubscribeDelivery) (raw string, gap bool, key *listenerwire.GapKey) {
		t.Helper()
		delivery.Consumer, delivery.Epoch, delivery.ConfirmsGap = true, "epoch-2", true
		answered := c.subscribe(t, string(mustJSON(t, listenerwire.SubscribeRequest{SessionID: c.sessionID, SelfSubscribed: true, Topics: []string{}, Delivery: &delivery})))
		if !c.deps.consumers.consumers.CreateUnderWay(c.sessionID) || slices.ContainsFunc(answered.Warnings, warnsStarting) {
			t.Fatalf("control: the registration of %s answered %s, want one that uses the other call's consumer while its own create is under way", c.sessionID, answered.raw)
		}
		var answer listenerwire.SubscribeResponse
		if err := json.Unmarshal([]byte(answered.raw), &answer); err != nil {
			t.Fatalf("decode the answer %s: %v", answered.raw, err)
		}
		return answered.raw, *answer.Delivery.Gap, answer.Delivery.GapKey
	}
	first, _ := c.streamSeqs(t)
	front, read := session.ExpiryKey{StreamID: session.FrontKeyStream(c.streamID), Sequence: max(first, 2) - 1}, uint64(1)

	raw, gap, key := register(listenerwire.SubscribeDelivery{Resume: &listenerwire.SubscribeResume{StreamID: "a-stream-before-this-one", Seq: &read}})
	if !gap || key == nil || session.ExpiryKey(*key) != front {
		t.Errorf("the answer to a session that comes back from another stream is %s, want a gap under %+v", raw, front)
	}
	confirmed := listenerwire.GapKey(front)
	if raw, gap, key := register(listenerwire.SubscribeDelivery{ConfirmedGap: &confirmed}); gap || key != nil {
		t.Errorf("the answer to the confirmation tells a gap again: %s", raw)
	}
	if record, _ := c.deps.known.Get(c.sessionID); !record.Expiry.HasConfirmed(front) {
		t.Errorf("the record holds %+v, want the confirmation of %+v", record.Expiry, front)
	}
}

func (c *cutOffCreate) moveTakesItsStart(t *testing.T) {
	t.Helper()
	consumers := c.deps.consumers.consumers
	if noted, err := consumers.NoteStart(testwait.Context(t), c.sessionID, c.later); !noted || err != nil {
		t.Fatalf("the note of the create's start = %t, %v", noted, err)
	}
	if start, underWay := consumers.StartUnderWay(c.sessionID); !underWay || start.StartSeq != 0 {
		t.Fatalf("control: the create of %s starts at %d, under way: %t; want it under way with no start", c.sessionID, start.StartSeq, underWay)
	}
}

func TestAStartThatASessionAsksCountsBesideACreateWhoseStartItsMoveTook(t *testing.T) {
	t.Parallel()
	c := startCutOffCreate(t, "ses_asks_beside_its_create", true, nil)
	c.moveTakesItsStart(t)

	again := c.subscribe(t, consumerResumeRegistration(c.sessionID, "epoch-2", c.streamID, c.asked-1))
	requireLateCreateAnswer(t, again, c.sessionID, c.streamID, c.asked)
	if !slices.ContainsFunc(again.Warnings, warnsStarting) {
		t.Errorf("the registration beside the create of %s warned %q, want it told that its consumer is still starting", c.sessionID, again.Warnings)
	}
}

func TestAReturnUsesTheConsumerThatStandsBesideACreateWhoseStartItsMoveTook(t *testing.T) {
	t.Parallel()
	c := startCutOffCreate(t, "ses_back_beside_its_create", true, nil)
	c.makeAt(t, c.asked)
	c.moveTakesItsStart(t)
	registered := c.entry(t, c.sessionID)
	registered.ConsumerStart, registered.ConsumerCreatedAt, registered.ConsumerUnconfirmed = c.asked, c.created(t, c.sessionID), ""
	if err := c.harness.sessions.Put(c.sessionID, registered); err != nil {
		t.Fatal(err)
	}

	again := c.subscribe(t, consumerRegistration(c.sessionID, "epoch-2"))
	requireLateCreateAnswer(t, again, c.sessionID, c.streamID, c.asked)
	if slices.ContainsFunc(again.Warnings, warnsStarting) {
		t.Errorf("the return that found the consumer of %s warned %q", c.sessionID, again.Warnings)
	}
}

func TestARegistrationWhoseConsumerIsReplacedBetweenItsPassesKeepsItsPlace(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sessionID string
		asks            bool
	}{
		{name: "the start that it asks for", sessionID: "ses_replaced_between_passes_asks", asks: true},
		{name: "the place of the consumer that its first pass found", sessionID: "ses_replaced_between_passes"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSessionConsumerRig(t)
			const followed = "notifications.dispatch.issue.PASSES-1.>"
			agent, name := contracts.LegacyAgentSubject(row.sessionID), fixedConsumerName(t, row.sessionID)
			rig.store(t, contracts.LegacyAgentSubject(row.sessionID+"_bystander"))
			first, asked, later := rig.store(t, agent), rig.store(t, agent), rig.store(t, agent)
			if _, err := rig.consumers.Ensure(testwait.Context(t), row.sessionID, []string{agent}, first); err != nil {
				t.Fatalf("make the consumer that the first pass finds: %v", err)
			}
			awaitSessionConsumerStored(t, rig.harness.client.Conn, row.sessionID)
			makeLater := rig.anotherConsumerAt(t, row.sessionID, later)
			registration, want := consumerRegistration(row.sessionID, "epoch-1", followed), first
			if row.asks {
				registration, want = consumerResumeRegistration(row.sessionID, "epoch-1", rig.streamID(t), asked-1, followed), asked
			}

			freezeRegistrationBudgets(rig.deps)
			passes := 0
			rig.deps.consumers.beforeRegister = func() {
				if passes++; passes != 2 {
					return
				}
				if recorded := rig.entry(t, row.sessionID).ConsumerStart; recorded != first {
					t.Errorf("control: the first pass recorded the start %d, want %d", recorded, first)
				}
				if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, name); err != nil {
					t.Fatalf("delete the consumer that the first pass found: %v", err)
				}
				makeLater()
			}
			rig.deps.consumers.beforeRepairPlan = sync.OnceFunc(func() {
				if _, err := rig.harness.registry.Remove(testwait.Context(t), row.sessionID, []string{followed}, store.RoleReleaseAuthority{}, nil); err != nil {
					t.Errorf("take %s out of the row that the first pass stored: %v", followed, err)
				}
			})
			answer := rig.subscribe(t, registration)
			rig.deps.consumers.beforeRegister, rig.deps.consumers.beforeRepairPlan = nil, nil
			if passes != 2 {
				t.Fatalf("control: the registration made %d passes, want 2", passes)
			}
			requireLateCreateAnswer(t, answer, row.sessionID, rig.streamID(t), want)
			if start, recorded := rig.startSeq(t, row.sessionID), rig.entry(t, row.sessionID).ConsumerStart; start != want || recorded != want {
				t.Errorf("the consumer of %s starts at %d and its record names %d, want %d", row.sessionID, start, recorded, want)
			}
		})
	}
}

func TestARegistrationWhoseCreateMeetsALaterConsumerIsToldThatItsOwnIsStarting(t *testing.T) {
	t.Parallel()
	c := startCutOffCreate(t, "ses_cut_off_beside_a_later_one", false, func(c *cutOffCreate) { c.makeAt(t, c.later) })
	if !c.deps.consumers.consumers.CreateUnderWay(c.sessionID) {
		t.Fatalf("control: the create of %s is not under way", c.sessionID)
	}
	if !slices.ContainsFunc(c.answer.Warnings, warnsStarting) {
		t.Errorf("the registration of %s whose create is under way beside a later consumer warned %q, want that the consumer is still starting", c.sessionID, c.answer.Warnings)
	}
}

type returningSession struct {
	here                 *relayRig
	there                *sessionConsumerRig
	create               *testnats.UnansweredRelay
	sessionID, streamID  string
	first, second, third uint64
}

func startCreateBesideAnotherListener(t *testing.T, sessionID string, inFlight bool) *returningSession {
	t.Helper()
	url, subject := testnats.URL(t), contracts.LegacyAgentSubject(sessionID)
	client := relayRigClient(t, url)
	r := &returningSession{sessionID: sessionID}
	r.create = testnats.StartUnansweredRelayOn(t, url, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+fixedConsumerName(t, sessionID))
	r.here = startUnownedRelayRig(t, newSessionConsumerRigWithConnectionsAt(t, client, url, r.create.URL(), nil, nil, time.Now), url, nil)
	r.there = newSessionConsumerRigWithConnectionsAt(t, client, url, url, nil, nil, time.Now)
	fake := clocktest.New(time.Now())
	r.here.deps.clock, r.here.deps.consumers.clock = fake, fake
	r.streamID = r.here.streamID(t)
	r.here.store(t, contracts.LegacyAgentSubject(sessionID+"_bystander"))
	r.first, r.second, r.third = r.here.store(t, subject), r.here.store(t, subject), r.here.store(t, subject)

	r.create.Arm(1)
	t.Cleanup(r.create.Drop)
	grace, answers := fake.Now().Add(consumerCreateGrace), make(chan *httptest.ResponseRecorder, 1)
	subscribeInBackground(r.here.sessionConsumerRig, consumerResumeRegistration(sessionID, "epoch-1", r.streamID, r.second), answers)
	testwait.Until(t, "the registration's create to be sent", func() (int, bool) {
		sent := r.create.Sent()
		return sent, sent == 1
	})
	if inFlight {
		fake.AwaitArmedAt(t, "the registration's grace for its create", grace)
		fake.Set(grace)
	} else {
		r.create.Drop()
	}
	told := decodeSubscribed(t, "the registration whose create no server answers", testwait.Receive(t, "the registration's answer", answers))
	requireLateCreateAnswer(t, told, sessionID, r.streamID, r.third)

	r.there.subscribe(t, consumerResumeRegistration(sessionID, "epoch-2", r.streamID, r.first-1))
	awaitSessionConsumerStored(t, r.there.harness.client.Conn, sessionID)
	if start := r.there.startSeq(t, sessionID); start != r.first {
		t.Fatalf("control: the other listener's consumer of %s starts at %d, want %d", sessionID, start, r.first)
	}
	return r
}

func (r *returningSession) confirmFirst(t *testing.T) {
	t.Helper()
	r.there.settle(t, r.sessionID, 1)
	awaitAckState(t, r.there.consumers, r.sessionID, 0, r.first)
	awaitSessionConsumerStored(t, r.there.harness.client.Conn, r.sessionID)
}

func (rig *sessionConsumerRig) anotherConsumerAt(t *testing.T, sessionID string, start uint64) (makeIt func()) {
	t.Helper()
	ctx := testwait.Context(t)
	standing, err := rig.consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	js, err := jetstream.New(rig.harness.client.Conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	config := standing.Config
	config.OptStartSeq = start
	return func() {
		t.Helper()
		if _, err := js.CreateConsumer(ctx, bus.Stream, config); err != nil {
			t.Fatalf("make the consumer of %s at %d with no word to a listener: %v", sessionID, start, err)
		}
		awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	}
}

func TestASessionThatReturnsWithNoStartDuringACreateIsOwedWhatItDidNotConfirm(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sessionID        string
		foundHere, stoppedHere bool
	}{
		{name: "found here and stopped here", sessionID: "ses_return_here_here", foundHere: true, stoppedHere: true},
		{name: "found here and stopped at another listener", sessionID: "ses_return_here_there", foundHere: true},
		{name: "served and stopped at another listener", sessionID: "ses_return_there_there"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := startCreateBesideAnotherListener(t, row.sessionID, false)
			if row.foundHere {
				if found := r.here.subscribe(t, consumerRegistration(r.sessionID, "epoch-3")); found.Delivery.ConsumerStart != r.first {
					t.Fatalf("control: the registration that found the other listener's consumer was told the start %d, want %d", found.Delivery.ConsumerStart, r.first)
				}
			}
			r.confirmFirst(t)
			if row.stoppedHere {
				r.here.deregister(t, r.sessionID, "")
			} else {
				r.there.deregister(t, r.sessionID, "")
			}
			if start, underWay := r.here.deps.consumers.consumers.StartUnderWay(r.sessionID); !underWay || start.StartSeq != r.third {
				t.Fatalf("control: the create at %d is under way: %t, from %d", r.third, underWay, start.StartSeq)
			}

			back := r.here.subscribe(t, consumerRegistration(r.sessionID, "epoch-4"))
			if start := back.Delivery.ConsumerStart; start != r.second {
				t.Errorf("the session that confirmed %d and returned with no start was told the start %d, want %d", r.first, start, r.second)
			}
			if promised := r.here.entry(t, r.sessionID).PromisedStart(); promised != r.second {
				t.Errorf("the session's record promises the start %d, want %d, the first message that the session did not confirm", promised, r.second)
			}
		})
	}
}

func TestAConsumerMadeAfterTheSessionsStopSkipsNothingThatTheSessionDidNotConfirm(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sessionID string
		here            bool
	}{
		{name: "the session returns to the listener that sent the create", sessionID: "ses_late_after_stop_here", here: true},
		{name: "the session returns to a listener that knows of no create", sessionID: "ses_late_after_stop_there"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := startCreateBesideAnotherListener(t, row.sessionID, false)
			r.confirmFirst(t)
			makeLate := r.there.anotherConsumerAt(t, r.sessionID, r.third)
			r.there.deregister(t, r.sessionID, "")
			makeLate()

			returns := r.there
			if row.here {
				returns = r.here.sessionConsumerRig
			}
			back := returns.subscribe(t, consumerRegistration(r.sessionID, "epoch-3"))
			if start := back.Delivery.ConsumerStart; start != r.second {
				t.Errorf("the session that confirmed %d and returned with no start was told the start %d, want %d", r.first, start, r.second)
			}
			if start := r.there.startSeq(t, r.sessionID); start != r.second {
				t.Errorf("the consumer of %s starts at %d, want %d, the first message that the session did not confirm", r.sessionID, start, r.second)
			}
		})
	}
}

func TestARegisteredSessionKeepsTheConsumerThatARestartMadeAfterWhatItConfirmed(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_restarted_while_registered"
	rig, subject := newSessionConsumerRig(t), contracts.LegacyAgentSubject(sessionID)
	first, second, third := rig.store(t, subject), rig.store(t, subject), rig.store(t, subject)
	confirm := func(seq uint64) {
		t.Helper()
		if start := rig.startSeq(t, sessionID); start != seq {
			t.Fatalf("control: the consumer of %s starts at %d, want %d", sessionID, start, seq)
		}
		awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
		rig.settle(t, sessionID, 1)
		awaitAckState(t, rig.consumers, sessionID, 0, seq)
	}
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	confirm(first)
	rig.deregister(t, sessionID, "")
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	confirm(second)
	makeAgain := rig.anotherConsumerAt(t, sessionID, third)
	if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, fixedConsumerName(t, sessionID)); err != nil {
		t.Fatalf("delete the consumer of %s, as a restart does: %v", sessionID, err)
	}
	makeAgain()

	next := rig.subscribe(t, consumerRegistration(sessionID, "epoch-3"))
	if told, start := next.Delivery.ConsumerStart, rig.startSeq(t, sessionID); told != third || start != third {
		t.Errorf("the session that confirmed %d was told the start %d and its consumer starts at %d, want %d for both, where the restart made it", second, told, start, third)
	}
}

func TestTheWalkAsksForThePlaceOfASessionThatAnotherListenersConsumerServes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sessionID string
		inFlight        bool
	}{
		{name: "beside a create that brought no answer", sessionID: "ses_walk_beside_unanswered"},
		{name: "beside a create in flight", sessionID: "ses_walk_beside_in_flight", inFlight: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := startCreateBesideAnotherListener(t, row.sessionID, row.inFlight)
			testwait.Until(t, "this listener to have the other one's registration", func() (time.Time, bool) {
				cached, _, _ := r.here.deps.sessions.CachedWithRevision(r.sessionID)
				return cached.ConsumerCreatedAt, !cached.ConsumerCreatedAt.IsZero()
			})
			if start, creating := r.here.deps.consumers.consumerCreating(r.sessionID); !creating || start.StartSeq != r.third {
				t.Fatalf("control: a create of %s is under way: %t, from %d; want the one from %d", r.sessionID, creating, start.StartSeq, r.third)
			}
			if floor, starting := r.here.relays.expiryStartFloor(r.sessionID, r.streamID); starting {
				t.Errorf("the walk takes %s to have read each message through %d, though its consumer starts at %d and it confirmed none; want the server asked", r.sessionID, floor, r.first)
			}
		})
	}
}

func TestTheWalkWaitsForTheConsumerThatReplacesTheOneOfTheRecord(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_walk_replaced"
	url, subject := testnats.URL(t), contracts.LegacyAgentSubject(sessionID)
	create := testnats.StartUnansweredRelayOn(t, url, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+fixedConsumerName(t, sessionID))
	rig := startUnownedRelayRig(t, newSessionConsumerRigWithConnectionsAt(t, relayRigClient(t, url), url, create.URL(), nil, nil, time.Now), url, nil)
	fake := clocktest.New(time.Now())
	rig.deps.clock, rig.deps.consumers.clock = fake, fake
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	read := rig.store(t, subject)
	if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, fixedConsumerName(t, sessionID)); err != nil {
		t.Fatalf("remove the consumer of %s with no word to the listener: %v", sessionID, err)
	}

	create.Arm(1)
	t.Cleanup(create.Drop)
	answers := make(chan *httptest.ResponseRecorder, 1)
	subscribeInBackground(rig.sessionConsumerRig, consumerResumeRegistration(sessionID, "epoch-2", rig.streamID(t), read), answers)
	testwait.Until(t, "the registration's create to be sent", func() (int, bool) {
		sent := create.Sent()
		return sent, sent == 1
	})
	if floor, starting := rig.relays.expiryStartFloor(sessionID, rig.streamID(t)); !starting || floor != read {
		t.Errorf("while the server makes the consumer of %s again the walk takes the floor %d, starting: %t; want %d, the sequence before the create's start", sessionID, floor, starting, read)
	}
	create.Drop()
	testwait.Receive(t, "the registration's answer", answers)
}
func TestARegistrationIsToldTheStartOfTheCreateThatAnotherCallSent(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_create_of_another_call"
	url, subject := testnats.URL(t), contracts.LegacyAgentSubject(sessionID)
	create := testnats.StartUnansweredRelayOn(t, url, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+fixedConsumerName(t, sessionID))
	rig := newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, create.URL(), nil, nil)
	rig.store(t, subject)
	other := rig.store(t, subject)
	create.Arm(1)
	ctx, end := context.WithCancel(testwait.Context(t))
	defer end()
	ended := make(chan error, 1)
	go func() {
		_, err := rig.deps.consumers.consumers.Ensure(ctx, sessionID, []string{subject}, other)
		ended <- err
	}()
	testwait.Until(t, "the other call's create to be sent", func() (int, bool) {
		sent := create.Sent()
		return sent, sent == 1
	})
	end()
	if err := testwait.Receive(t, "the other call to end", ended); !errors.Is(err, context.Canceled) {
		t.Fatalf("the other call's create, which no server answers = %v, want its cancellation", err)
	}

	answer := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	requireLateCreateAnswer(t, answer, sessionID, rig.streamID(t), other)
	if sent := create.Sent(); sent != 1 {
		t.Errorf("%d creates of the consumer were sent, want only the other call's", sent)
	}
}

func TestARegistrationWhoseCreateWasCutOffIsToldThatItsConsumerIsStarting(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_create_cut_off"
	url := testnats.URL(t)
	create := testnats.StartUnansweredRelayOn(t, url, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+fixedConsumerName(t, sessionID))
	rig := newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, create.URL(), nil, nil)
	delivery, fake := rig.deps.consumers, clocktest.New(time.Now())
	rig.deps.clock, delivery.clock = fake, fake
	looked := make(chan consumerLook, 8)
	delivery.looks = &consumerLooks{relayed: func(session.SessionEntry) bool { return true }, onLook: func(look consumerLook) { looked <- look }}
	rig.store(t, contracts.LegacyAgentSubject(sessionID))
	create.Arm(1)
	answers := make(chan *httptest.ResponseRecorder, 1)
	registerInBackground(rig, sessionID, answers)
	testwait.Until(t, "the registration's create to be sent", func() (int, bool) {
		sent := create.Sent()
		return sent, sent == 1
	})
	create.Drop()

	answer := decodeSubscribed(t, "the registration whose create was cut off", testwait.Receive(t, "the registration's answer", answers))
	start, underWay := delivery.consumers.StartUnderWay(sessionID)
	if !underWay {
		t.Fatal("the create that was cut off after it was sent is not under way")
	}
	requireLateCreateAnswer(t, answer, sessionID, rig.streamID(t), start.StartSeq)
	if !slices.ContainsFunc(answer.Warnings, warnsStarting) {
		t.Errorf("the registration whose create was cut off warned %q, want that the consumer is still starting", answer.Warnings)
	}
	look := testwait.Receive(t, "the registration's look at the consumer", looked)
	if !slices.ContainsFunc(look.steps, func(step bus.SessionConsumerStep) bool {
		return step.Kind == bus.ConsumerCreateSent && step.Create.Open()
	}) {
		t.Errorf("the registration's look holds the steps %+v, want its create, which can still make the consumer", look.steps)
	}
	if promised := rig.entry(t, sessionID).PromisedStart(); promised != start.StartSeq {
		t.Errorf("the session's record promises the start %d to the next registration, want the told start %d", promised, start.StartSeq)
	}
	if sent := create.Sent(); sent != 1 {
		t.Errorf("%d creates of the consumer were sent, want one", sent)
	}
}

func TestASessionThatEndedIsNotStartingWhileItsCreateIsUnderWay(t *testing.T) {
	t.Parallel()
	r := startUnansweredCreate(t, "ses_ended_with_its_create")
	streamID, told := r.streamID(t), r.answer.Delivery.ConsumerStart
	if floor, starting := r.relays.expiryStartFloor(r.sessionID, streamID); !starting || floor != told-1 {
		t.Errorf("the walk takes floor %d for a live session whose create is under way, starting: %t; want %d, the sequence before the start that the session was told", floor, starting, told-1)
	}
	r.deregister(t, r.sessionID, "")
	if !r.relays.runs.wait(testwait.Context(t)) {
		t.Fatalf("the relay of %s still runs once the session ended", r.sessionID)
	}
	if !r.deps.consumers.consumers.CreateUnderWay(r.sessionID) {
		t.Fatal("the session's end settled its create")
	}
	if r.relays.expiryStarting(r.sessionID) {
		t.Error("the expiry walk takes a session that ended as one whose relay is starting, because its create is under way")
	}
	if floor, starting := r.relays.expiryStartFloor(r.sessionID, streamID); starting {
		t.Errorf("the walk takes floor %d from the create of a session that ended, want it to ask the server", floor)
	}
}

func TestARelayStopsLookingForTheConsumerOfASessionThatEnded(t *testing.T) {
	t.Parallel()
	r := startUnansweredCreate(t, "ses_ended_while_starting")
	first := firstCreateLook(r.sessionID)
	r.fake.AwaitArmedAt(t, "the first look for the consumer", r.unsent.Add(first))
	r.fake.Set(r.unsent.Add(first))
	r.fake.AwaitArmedAt(t, "the second look for the consumer", r.unsent.Add(first+nextConsumerLook(first)))
	r.deregister(t, r.sessionID, "")
	if !r.relays.runs.wait(testwait.Context(t)) {
		t.Fatalf("the relay of %s still looks for its consumer once the session ended", r.sessionID)
	}
	reads := r.looks.Sent()
	r.awaitMade(t)
	r.fake.Advance(2 * relayRetryMax)
	if sent := r.looks.Sent(); sent != reads {
		t.Errorf("the listener read the consumer of an ended session %d more times", sent-reads)
	}
	if got := len(r.standIn.frames); got != 0 {
		t.Errorf("the ended session received %d messages", got)
	}
	r.requireOneCreate(t)
}

func TestTheLooksForManyConsumersAreSpread(t *testing.T) {
	t.Parallel()
	const sessions = 150
	inSecond := map[int]int{}
	for n := range sessions {
		at, wait := time.Duration(0), firstCreateLook(fmt.Sprintf("ses_%04d", n))
		for at < 3*time.Minute {
			at += wait
			inSecond[int(at/time.Second)]++
			wait = nextConsumerLook(wait)
		}
	}
	for second, looks := range inSecond {
		most := sessions
		switch {
		case second >= 30:
			most = sessions / 6
		case second >= 3:
			most = sessions / 2
		}
		if looks > most {
			t.Errorf("%d sessions send %d looks in second %d after their creates' bound, want at most %d", sessions, looks, second, most)
		}
	}
	steady := 0
	for second := 60; second < 90; second++ {
		steady += inSecond[second]
	}
	if steady != sessions {
		t.Errorf("%d sessions send %d looks in 30 s, want one each", sessions, steady)
	}
}

func TestAConsumerDeletedWhileTheServerCountsExpiresNothingUncounted(t *testing.T) {
	t.Parallel()
	const sessionID, counted = "ses_deleted_while_counted", "answers.counted"
	url := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+fixedConsumerName(t, sessionID))
	rig := newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, relay.URL(), nil, nil)
	met := metrics.New()
	rig.deps.consumers.outcomes = newDeliveryOutcomes(met)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	publish(t, rig.harness.client, newEnvelope("agent", contracts.LegacyAgentSubject(sessionID), "owed"))
	testwait.Until(t, "the consumer of "+sessionID+" to owe the message", func() (uint64, bool) {
		info, err := rig.consumers.Info(testwait.Context(t), sessionID)
		if err != nil {
			return 0, false
		}
		return info.NumPending, info.NumPending == 1
	})
	testnats.CountOn(t, testnats.Connect(t, url), counted, relay.Subject())
	relay.Misdirect(0, 1<<10, counted)
	rig.deregister(t, sessionID, "")
	rig.requireNoConsumer(t, sessionID)
	requireCounts(t, met, outcomeCounts{expirySeries(expirySessionGone): 0, outcomeSeries(outcomeExpired): 0})
}

func requireLateCreateAnswer(t *testing.T, answer subscribeAnswer, sessionID, streamID string, fixed uint64) {
	t.Helper()
	if answer.Delivery == nil || answer.Delivery.Mode != "consumer" || answer.Delivery.Subject != bus.DeliverSubject(sessionID) ||
		answer.Delivery.StreamID != streamID || answer.Delivery.ConsumerStart != fixed || answer.Delivery.Gap == nil || *answer.Delivery.Gap {
		t.Fatalf("registration answered %s, want consumer mode on %s in stream %s at answered start %d with no gap", answer.raw, bus.DeliverSubject(sessionID), streamID, fixed)
	}
}

func requireAnsweredCreateFailureWarning(t *testing.T, what string, warnings []string, sessionID, cause string, start uint64) {
	t.Helper()
	if !slices.ContainsFunc(warnings, func(warning string) bool {
		sequences := strings.FieldsFunc(warning, func(r rune) bool { return r < '0' || r > '9' })
		return strings.Contains(warning, sessionID) && strings.Contains(warning, cause) &&
			strings.Contains(warning, "create") && strings.Contains(warning, "failed") &&
			strings.Contains(warning, "after") && strings.Contains(warning, "registration") &&
			strings.Contains(warning, "answered") && strings.Contains(warning, "start") &&
			strings.Contains(warning, "sequence") && slices.Contains(sequences, jsonUint(start))
	}) {
		t.Fatalf("%s warned %q, want the prior consumer create failure after the registration answer, naming session %s, cause %q and answered start %d", what, warnings, sessionID, cause, start)
	}
}
