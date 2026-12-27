package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type silentStore struct {
	uri                    string
	owner                  *Client
	listener               *SessionConsumers
	logs                   *capturedLogs
	kv                     natsgo.KeyValue
	writes, reads, records *testnats.UnansweredRelay
}

func newSilentStore(t *testing.T, sessionID string) *silentStore {
	t.Helper()
	r := &silentStore{uri: testnats.URL(t), logs: captureLogs()}
	r.writes = testnats.StartUnansweredRelayOn(t, r.uri, savedStartKeys(sessionID)+thisListener)
	r.reads = testnats.StartUnansweredRelayOn(t, r.writes.URL(), jsAPI("STREAM.MSG.GET", savedStartStream))
	r.records = testnats.StartUnansweredRelayOn(t, r.reads.URL(), storedMessageAPI)
	r.owner, _ = restartClients(t, []string{r.uri}, []string{r.uri})
	r.listener = loggingListener(t, []string{r.records.URL()}, r.logs.logger)
	r.listener.starts.listener = thisListener
	r.kv = startStoreKV(t, r.owner, r.listener)
	return r
}

type storeAnswers func(t *testing.T, consumers *SessionConsumers, what string, call func(context.Context) error) error

func inTime(t *testing.T, consumers *SessionConsumers, _ string, call func(context.Context) error) error {
	t.Helper()
	ctx, cancel := limitedOnItsClock(t, consumers, restartTimeLimit)
	defer cancel()
	return call(ctx)
}

func startOnItsClock(t *testing.T, consumers *SessionConsumers, call func(context.Context) error) <-chan error {
	t.Helper()
	ctx, cancel := limitedOnItsClock(t, consumers, restartTimeLimit)
	t.Cleanup(cancel)
	ended := make(chan error, 1)
	go func() { ended <- call(ctx) }()
	return ended
}

func noAnswerWithin(span time.Duration, relays ...*testnats.UnansweredRelay) storeAnswers {
	return func(t *testing.T, consumers *SessionConsumers, what string, call func(context.Context) error) error {
		t.Helper()
		for _, relay := range relays {
			relay.Arm(1)
		}
		ended := startOnItsClock(t, consumers, call)
		for _, relay := range relays {
			testnats.AwaitSent(t, relay, 1, what, ended)
			heldClock(consumers).Advance(span)
		}
		return testwait.Receive(t, "the end of "+what, ended)
	}
}

func limitPassed(t *testing.T, consumers *SessionConsumers, what string, call func(context.Context) error) error {
	t.Helper()
	held := heldClock(consumers)
	limit := held.Now().Add(savedStartAnswerWait)
	ended := startOnItsClock(t, consumers, call)
	testwait.Until(t, what+" to wait for the store or to end", func() (string, bool) {
		armed := held.Armed()
		return fmt.Sprintf("the limits armed: %v", armed), len(ended) > 0 || slices.ContainsFunc(armed, limit.Equal)
	})
	held.Advance(savedStartAnswerWait)
	return testwait.Receive(t, "the end of "+what, ended)
}

func restartWithin(t *testing.T, answers storeAnswers, consumers *SessionConsumers, s cutSession, what string) (SessionConsumerStart, error) {
	t.Helper()
	var made SessionConsumerStart
	err := answers(t, consumers, what, func(ctx context.Context) (err error) {
		made, err = consumers.RestartAtFloor(ctx, s.id, s.filters)
		return err
	})
	return made, err
}

func requireUnknownSaveKeepsTheConsumer(t *testing.T, answers storeAnswers, consumers *SessionConsumers, s cutSession, try string) {
	t.Helper()
	created := consumerInfo(t, consumers, s.id).Created
	if start, err := restartWithin(t, answers, consumers, s, try); !errors.Is(err, ErrStartStoreUnknown) {
		t.Fatalf("%s = %+v, %v; want ErrStartStoreUnknown", try, start, err)
	}
	if after := consumerInfo(t, consumers, s.id).Created; !after.Equal(created) {
		t.Fatalf("%s left a consumer created at %v, want the one of %v: nothing may be deleted", try, after, created)
	}
}

func requireRestartServes(t *testing.T, answers storeAnswers, consumers *SessionConsumers, s cutSession, try string) {
	t.Helper()
	start, err := restartWithin(t, answers, consumers, s, try)
	if err != nil || !start.Created || start.StartSeq != s.unseen {
		t.Fatalf("%s = %+v, %v; want the consumer made again at %d within %s", try, start, err, s.unseen, restartTimeLimit)
	}
	requireNext(t, pullSession(t, consumers, s.id), s.unseen, "the message the session never saw")
}

func waitForOwedAgain(t *testing.T, owner *Client, consumers *SessionConsumers, sessionID string) {
	t.Helper()
	waitUntil(t, "a message to wait for an ack and no request to wait", func() (bool, string) {
		info := consumerInfo(t, consumers, sessionID)
		return info.NumAckPending > 0 && info.NumWaiting == 0, fmt.Sprintf("%d messages, %d requests", info.NumAckPending, info.NumWaiting)
	})
	waitForStoredState(t, owner, sessionID)
}

func waitForConfirmedSave(t *testing.T, listener *SessionConsumers, sessionID string) {
	t.Helper()
	waitUntil(t, "the store's answer to the save that the restart did not wait for", func() (bool, string) {
		listener.starts.mu.Lock()
		defer listener.starts.mu.Unlock()
		held := listener.starts.sessions[sessionID]
		return held != nil && held.confirmed, fmt.Sprintf("%+v", held)
	})
}

func requireGoesOnLine(t *testing.T, logs *capturedLogs) {
	t.Helper()
	const line = "a relay restart goes on without waiting for its saved start: the store of saved starts gave no usable answer before"
	if got := logs.recordsWithMsg(t, line); len(got) != 1 {
		t.Errorf("the listener logged %q %d times, want once:\n%s", line, len(got), logs.String())
	}
}

func TestTheThirdRestartGoesOnWithoutASilentStore(t *testing.T) {
	t.Parallel()
	const session = "ses_silent_save"
	r := newSilentStore(t, session)
	s := leaveUnseenMessage(t, r.owner, r.listener, session, true)
	silent := noAnswerWithin(savedStartAnswerWait, r.writes)
	requireUnknownSaveKeepsTheConsumer(t, silent, r.listener, s, "the first restart")
	requireUnknownSaveKeepsTheConsumer(t, silent, r.listener, s, "the second restart")
	r.writes.Arm(1)
	requireRestartServes(t, inTime, r.listener, s, "the third restart, which waits for no answer")
	requireGoesOnLine(t, r.logs)
}

func TestTheThirdRestartGoesOnWithoutABucketThatNoAnswerNames(t *testing.T) {
	t.Parallel()
	for _, call := range []string{"STREAM.INFO", "STREAM.CREATE"} {
		t.Run("no answer to "+call, func(t *testing.T) {
			t.Parallel()
			const session = "ses_silent_bucket"
			uri := testnats.URL(t)
			relay := testnats.StartUnansweredRelayOn(t, uri, jsAPI(call, savedStartStream))
			owner, consumers := restartClients(t, []string{uri}, []string{relay.URL()})
			s := leaveUnseenMessage(t, owner, consumers, session, true)
			relay.Arm(100)
			requireUnknownSaveKeepsTheConsumer(t, limitPassed, consumers, s, "the first restart")
			requireUnknownSaveKeepsTheConsumer(t, limitPassed, consumers, s, "the second restart")
			requireRestartServes(t, limitPassed, consumers, s, "the third restart")
		})
	}
}

func TestTheFirstSavesAtOnceMakeOneStore(t *testing.T) {
	t.Parallel()
	const sessions = 8
	uri := testnats.URL(t)
	owner, first := restartClients(t, []string{uri}, []string{uri})
	listeners := []*SessionConsumers{first, restartingListener(t, []string{uri})}
	creates, err := owner.Connection().SubscribeSync(jsAPI("STREAM.CREATE", savedStartStream))
	if err != nil {
		t.Fatalf("subscribe the creates of the store: %v", err)
	}
	var waiting []cutSession
	for i := range sessions {
		waiting = append(waiting, leaveUnseenMessage(t, owner, listeners[i%2], fmt.Sprintf("ses_first_save_%d", i), true))
	}
	if _, err := owner.JS().StreamInfo(savedStartStream); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("the store before the first save: %v, want none: a registration makes none", err)
	}
	var ends []<-chan error
	for i, s := range waiting {
		ends = append(ends, startRestart(testwait.Context(t), listeners[i%2], s))
	}
	for i, end := range ends {
		if err := testwait.Receive(t, "the end of a first restart", end); err != nil {
			t.Errorf("the first restart of %s: %v", waiting[i].id, err)
		}
	}
	if err := owner.Connection().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the subscription of the creates: %v", err)
	}
	if sent, _, err := creates.Pending(); err != nil || sent < 1 || sent > len(listeners) {
		t.Errorf("%d listeners sent %d creates of the store (%v), want at most one each", len(listeners), sent, err)
	}
	kv, err := owner.JS().KeyValue(ConsumerRepairsBucket)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	if keys, err := kv.Keys(); err != nil || len(keys) != sessions {
		t.Errorf("the store holds %v (%v), want a start of each of the %d sessions", keys, err, sessions)
	}
}

func TestALookupWhoseAnswerIsLostHoldsNoOtherSession(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	lookups := testnats.StartUnansweredRelayOn(t, uri, jsAPI("STREAM.INFO", savedStartStream))
	owner, consumers := restartClients(t, []string{uri}, []string{lookups.URL()})
	first, second := newCutSession("ses_lookup_lost"), newCutSession("ses_lookup_beside")
	first.resume = publishStored(t, owner, first.topic, "before both sessions")
	second.resume = first.resume
	lookups.Arm(1)
	waiting := startOnItsClock(t, consumers, func(ctx context.Context) error { return registerCutSession(ctx, consumers, first) })
	testnats.AwaitSent(t, lookups, 1, "the registration whose lookup gets no answer", waiting)

	if err := inTime(t, consumers, "the second registration", func(ctx context.Context) error { return registerCutSession(ctx, consumers, second) }); err != nil {
		t.Fatalf("the registration of another session meanwhile: %v", err)
	}
	if len(waiting) > 0 {
		t.Fatalf("control: the first registration ended with %v, want it to wait still", <-waiting)
	}
	heldClock(consumers).Advance(restartTimeLimit)
	if err := testwait.Receive(t, "the end of the first registration", waiting); !errors.Is(err, ErrStartStoreUnknown) {
		t.Fatalf("the registration whose lookup got no answer = %v, want ErrStartStoreUnknown", err)
	}
}

func TestALookupThatAnswersTooLateForItsSaveServesTheNextOne(t *testing.T) {
	t.Parallel()
	const session = "ses_lookup_late"
	uri := testnats.URL(t)
	lookups := testnats.StartUnansweredRelayOn(t, uri, jsAPI("STREAM.INFO", savedStartStream))
	owner, first := restartClients(t, []string{uri}, []string{uri})
	kv := startStoreKV(t, owner, first)
	s := leaveUnseenMessage(t, owner, first, session, true)
	restarting := savingListener(t, []string{lookups.URL()})
	release := make(chan struct{})
	lookups.HoldNext(release)
	ended := startOnItsClock(t, restarting, func(ctx context.Context) error {
		_, err := restarting.RestartAtFloor(ctx, session, s.filters)
		return err
	})
	testnats.AwaitSent(t, lookups, 1, "the restart whose lookup is answered late", ended)
	heldClock(restarting).Advance(savedStartAnswerWait)
	if err := testwait.Receive(t, "the end of that restart", ended); !errors.Is(err, ErrStartStoreUnknown) {
		t.Fatalf("the restart whose lookup got no answer in time = %v, want ErrStartStoreUnknown", err)
	}
	heldClock(restarting).Advance(savedStartAnswerWait / 2)
	close(release)
	waitUntil(t, "the late answer to tell the listener about the bucket", func() (bool, string) {
		restarting.starts.mu.Lock()
		defer restarting.starts.mu.Unlock()
		return restarting.starts.judged, "the bucket is not known yet"
	})

	lookups.Arm(100)
	requireRestartServes(t, inTime, restarting, s, "the next restart")
	requireSaved(t, kv, session, thisListener, s.unseen)
}

func TestARegistrationFindsAStoreWhoseCreateStillWaitsForItsAnswer(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	link := testnats.StartReplyHold(t, uri)
	owner, making := restartClients(t, []string{uri}, []string{link.URL()})
	other := leaveUnseenMessage(t, owner, making, "ses_create_waits", true)
	created := link.Hold(jsAPI("STREAM.CREATE", savedStartStream))
	saving := startOnItsClock(t, making, func(ctx context.Context) error {
		_, err := making.RestartAtFloor(ctx, other.id, other.filters)
		return err
	})
	testwait.Receive(t, "the server's answer to the create of the store", created.Withheld())

	ending := restartingListener(t, []string{uri})
	s := leaveUnseenMessage(t, owner, ending, "ses_create_beside", true)
	ending.SetCreateFault(failCall)
	requireCut(t, startRestart(testwait.Context(t), ending, s))
	ending.Close()
	if err := registerCutSession(testwait.Context(t), making, s); err != nil {
		t.Fatalf("the registration beside the create of the store: %v", err)
	}
	if got := consumerInfo(t, making, s.id).Config.OptStartSeq; got != s.unseen {
		t.Errorf("the consumer starts at %d, want %d, which the listener that ended saved", got, s.unseen)
	}
	link.Forward(t)
	if err := testwait.Receive(t, "the end of the restart that made the store", saving); err != nil {
		t.Fatalf("the restart that made the store: %v", err)
	}
}

func TestAStoreThatIsGoneIsMadeAgain(t *testing.T) {
	t.Parallel()
	const session = "ses_store_gone"
	uri := testnats.URL(t)
	owner, _ := restartClients(t, []string{uri}, []string{uri})
	consumers := savingListener(t, []string{uri})
	startStoreKV(t, owner, consumers)
	s := leaveUnseenMessage(t, owner, consumers, session, true)
	if err := owner.JS().DeleteKeyValue(ConsumerRepairsBucket); err != nil {
		t.Fatalf("delete the store: %v", err)
	}
	for _, try := range []string{"the restart that finds the store gone", "the restart after it"} {
		if start, err := restartWithin(t, inTime, consumers, s, try); err != nil || start.StartSeq != s.unseen {
			t.Fatalf("%s = %+v, %v; want a start at %d", try, start, err, s.unseen)
		}
		pull := pullSession(t, consumers, session)
		requireNext(t, pull, s.unseen, "the message the relay holds back again")
		pull.Stop()
		waitForOwedAgain(t, owner, consumers, session)
	}
	kv, err := owner.JS().KeyValue(ConsumerRepairsBucket)
	if err != nil {
		t.Fatalf("open the store that the second restart made: %v", err)
	}
	requireSaved(t, kv, session, thisListener, s.unseen)
}

func TestTheThirdRestartGoesOnWithoutAStoreThatHasNoLeader(t *testing.T) {
	t.Parallel()
	const session, missing = "ses_leaderless_save", "ses_leaderless_read"
	cluster := testnats.StartCluster(t, 3)
	js := cluster.JetStream(t)
	config, err := bucketStreamConfig(&natsgo.KeyValueConfig{Bucket: ConsumerRepairsBucket, History: 1, TTL: SavedStartAge, Storage: natsgo.FileStorage, Replicas: 1}, "2.15.0")
	if err != nil {
		t.Fatalf("configure the store: %v", err)
	}
	made, err := js.AddStream(config)
	if err != nil {
		t.Fatalf("make the store with one copy: %v", err)
	}
	host := cluster.Member(made.Cluster.Leader)
	var urls []string
	for i, url := range cluster.URLs() {
		if i != host {
			urls = append(urls, url)
		}
	}
	reads := testnats.StartUnansweredRelayOn(t, urls[1], jsAPI("STREAM.MSG.GET", savedStartStream))
	owner, _ := restartClients(t, urls[:1], urls[1:], WithReplicas(3))
	logs := captureLogs()
	consumers := loggingListener(t, []string{reads.URL()}, logs.logger)
	if err := consumers.starts.find(testwait.Context(t), false); err != nil {
		t.Fatalf("find the store: %v", err)
	}
	if _, err := consumers.Ensure(testwait.Context(t), session, newCutSession(session).filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	testnats.AwaitConsumerCopies(t, consumers.client.JS(), Stream, fixedName(t, session), 3)
	s := leaveUnseenMessage(t, owner, consumers, session, true)
	cluster.Servers[host].Stop(t)
	asked, err := consumers.client.Connection().JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on the listener's connection: %v", err)
	}
	again := testnats.NewReadLimit()
	awaitLeaders := func() {
		t.Helper()
		waitUntil(t, "the stream and the consumer to have a leader", func() (bool, string) {
			stream, streamErr := testnats.ReadAgain(testwait.Context(t), again, func(ctx context.Context) (*natsgo.StreamInfo, error) {
				return asked.StreamInfo(Stream, natsgo.Context(ctx))
			})
			info, err := testnats.ReadAgain(testwait.Context(t), again, func(ctx context.Context) (*natsgo.ConsumerInfo, error) {
				return asked.ConsumerInfo(Stream, fixedName(t, session), natsgo.Context(ctx))
			})
			led := streamErr == nil && stream.Cluster != nil && stream.Cluster.Leader != "" && err == nil && info.Cluster != nil && info.Cluster.Leader != ""
			return led, fmt.Sprintf("%v, %v", streamErr, err)
		})
	}
	awaitLeaders()

	requireUnknownSaveKeepsTheConsumer(t, limitPassed, consumers, s, "the first restart")
	requireUnknownSaveKeepsTheConsumer(t, limitPassed, consumers, s, "the second restart")
	if start := restartOnACluster(t, consumers, session, s.filters); !start.Created || start.StartSeq != s.unseen {
		t.Fatalf("the third restart = %+v; want the consumer made again at %d", start, s.unseen)
	}
	requireGoesOnLine(t, logs)
	awaitLeaders()
	requireNext(t, pullSession(t, consumers, session), s.unseen, "the message the session never saw")

	other := newCutSession(missing)
	reads.PassThenDrop(1000, 0)
	ended := startOnItsClock(t, consumers, func(ctx context.Context) error { return registerCutSession(ctx, consumers, other) })
	testnats.AwaitSent(t, reads, 1, "the registration", ended)
	heldClock(consumers).Advance(restartTimeLimit)
	if err := testwait.Receive(t, "the end of the registration", ended); !errors.Is(err, ErrStartStoreUnknown) {
		t.Fatalf("the registration of a session with no consumer = %v, want ErrStartStoreUnknown", err)
	}
	requireNoConsumer(t, consumers, missing)
}

func TestAnErrorOfTheStoreIsNoRefusal(t *testing.T) {
	t.Parallel()
	const session = "ses_full_store"
	uri := testnats.URL(t)
	owner, first := restartClients(t, []string{uri}, []string{uri})
	startStoreKV(t, owner, first)
	info, err := owner.JS().StreamInfo(savedStartStream)
	if err != nil {
		t.Fatalf("read the store's settings: %v", err)
	}
	info.Config.MaxBytes = 1
	if _, err := owner.JS().UpdateStream(&info.Config); err != nil {
		t.Fatalf("leave the store no room: %v", err)
	}
	consumers := savingListener(t, []string{uri})
	s := leaveUnseenMessage(t, owner, consumers, session, true)
	requireUnknownSaveKeepsTheConsumer(t, inTime, consumers, s, "a restart whose save the store answers with an error")
}

func answerWithoutALeader(t *testing.T, owner *Client) string {
	t.Helper()
	const subject = "envoy.test.leaderless"
	answers, err := owner.Conn.Subscribe(subject, func(request *natsgo.Msg) {
		_ = request.Respond([]byte(`{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`))
	})
	if err != nil {
		t.Fatalf("answer as a store without a leader: %v", err)
	}
	t.Cleanup(func() { _ = answers.Unsubscribe() })
	if err := owner.Conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	return subject
}

func TestTheErrorOfAStoreWithoutALeaderIsNoMissingStore(t *testing.T) {
	t.Parallel()
	t.Run("after a save that nobody took", func(t *testing.T) {
		t.Parallel()
		const session = "ses_leaderless_error_save"
		uri := testnats.URL(t)
		writes := testnats.StartUnansweredRelayOn(t, uri, savedStartKeys(session)+thisListener)
		lookups := testnats.StartUnansweredRelayOn(t, writes.URL(), jsAPI("STREAM.INFO", savedStartStream))
		owner, _ := restartClients(t, []string{uri}, []string{uri})
		listener := savingListener(t, []string{lookups.URL()})
		startStoreKV(t, owner, listener)
		s := leaveUnseenMessage(t, owner, listener, session, true)
		writes.Misdirect(0, 1, "envoy.test.nobody")
		lookups.Misdirect(0, 1, answerWithoutALeader(t, owner))
		requireUnknownSaveKeepsTheConsumer(t, inTime, listener, s, "the restart")
		if sent := lookups.Sent(); sent != 1 {
			t.Errorf("control: the listener asked %d times whether the store stands, want once", sent)
		}
	})
	t.Run("after a read", func(t *testing.T) {
		t.Parallel()
		const session = "ses_unknown_read"
		r := newSilentStore(t, session)
		s := leaveUnseenMessage(t, r.owner, r.listener, session, true)
		leaveNoConsumer(t, r)
		r.reads.Misdirect(0, 1, answerWithoutALeader(t, r.owner))
		if err := inTime(t, r.listener, "the registration", func(ctx context.Context) error { return registerCutSession(ctx, r.listener, s) }); !errors.Is(err, ErrStartStoreUnknown) {
			t.Fatalf("the registration = %v, want ErrStartStoreUnknown", err)
		}
		requireNoConsumer(t, r.listener, session)
	})
}

func TestUnknownAnswersAreCountedInARowForEachSession(t *testing.T) {
	t.Parallel()
	const session, other = "ses_counted", "ses_counted_other"
	r := newSilentStore(t, session)
	others := testnats.StartUnansweredRelayOn(t, r.records.URL(), savedStartKeys(other)+thisListener)
	listener := savingListener(t, []string{others.URL()})
	startStoreKV(t, r.owner, listener)
	s, o := leaveUnseenMessage(t, r.owner, listener, session, true), leaveUnseenMessage(t, r.owner, listener, other, true)

	silent := noAnswerWithin(savedStartAnswerWait, r.writes)
	requireUnknownSaveKeepsTheConsumer(t, silent, listener, s, "the first restart")
	requireUnknownSaveKeepsTheConsumer(t, silent, listener, s, "the second restart")
	requireUnknownSaveKeepsTheConsumer(t, noAnswerWithin(savedStartAnswerWait, others), listener, o, "the other session's first restart")
	if start, err := restartWithin(t, inTime, listener, s, "the restart whose save the store answers"); err != nil || start.StartSeq != s.unseen {
		t.Fatalf("the restart whose save the store answers = %+v, %v; want a start at %d", start, err, s.unseen)
	}
	waitForConfirmedSave(t, listener, session)
	pull := pullSession(t, listener, session)
	requireNext(t, pull, s.unseen, "the message the relay holds back again")
	pull.Stop()
	waitForOwedAgain(t, r.owner, listener, session)
	requireUnknownSaveKeepsTheConsumer(t, silent, listener, s, "the first restart after a known answer")
}

func leaveNoConsumer(t *testing.T, r *silentStore) {
	t.Helper()
	if err := r.owner.JS().DeleteConsumer(Stream, fixedName(t, "ses_unknown_read")); err != nil {
		t.Fatalf("delete the consumer as another listener does: %v", err)
	}
}

func TestACreateWithAStartInMemoryAndAnUnknownStore(t *testing.T) {
	t.Parallel()
	const session = "ses_unknown_read"
	putLower := func(t *testing.T, r *silentStore) {
		t.Helper()
		state := streamStateOf(t, r.listener)
		putStart(t, r.kv, session, "another-listener", savedStart{Start: 1, StreamID: state.id, LastSeq: state.lastSeq})
	}
	requireUnknown := func(t *testing.T, r *silentStore, answers storeAnswers, s cutSession, try string) {
		t.Helper()
		if start, err := restartWithin(t, answers, r.listener, s, try); !errors.Is(err, ErrStartStoreUnknown) {
			t.Fatalf("%s = %+v, %v; want ErrStartStoreUnknown", try, start, err)
		}
		requireNoConsumer(t, r.listener, session)
	}
	t.Run("a saved start waits for the store twice and then goes on", func(t *testing.T) {
		t.Parallel()
		r := newSilentStore(t, session)
		s := leaveUnseenMessage(t, r.owner, r.listener, session, true)
		r.listener.SetCreateFault(failCall)
		requireCut(t, startRestart(testwait.Context(t), r.listener, s))
		r.listener.SetCreateFault(nil)
		putLower(t, r)
		silent := noAnswerWithin(savedStartAnswerWait, r.reads)
		requireUnknown(t, r, silent, s, "the first try")
		requireUnknown(t, r, silent, s, "the second try")
		requireRestartServes(t, silent, r.listener, s, "the third try")
	})
	t.Run("a saved start waits twice for the resume record, though the store answers", func(t *testing.T) {
		t.Parallel()
		r := newSilentStore(t, session)
		s := leaveUnseenMessage(t, r.owner, r.listener, session, true)
		r.listener.SetCreateFault(failCall)
		requireCut(t, startRestart(testwait.Context(t), r.listener, s))
		r.listener.SetCreateFault(nil)
		silent := noAnswerWithin(savedStartAnswerWait, r.records)
		for _, try := range []string{"the first try", "the second try"} {
			if start, err := restartWithin(t, silent, r.listener, s, try); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("%s = %+v, %v; want the end of the read of the resume record", try, start, err)
			}
			requireNoConsumer(t, r.listener, session)
		}
		requireRestartServes(t, silent, r.listener, s, "the third try")
	})
	t.Run("a start counts as saved once the save that its restart did not wait for is confirmed", func(t *testing.T) {
		t.Parallel()
		r := newSilentStore(t, session)
		s := leaveUnseenMessage(t, r.owner, r.listener, session, true)
		silent := noAnswerWithin(savedStartAnswerWait, r.writes)
		requireUnknownSaveKeepsTheConsumer(t, silent, r.listener, s, "the first restart")
		requireUnknownSaveKeepsTheConsumer(t, silent, r.listener, s, "the second restart")
		r.listener.SetCreateFault(failCall)
		requireCut(t, startRestart(testwait.Context(t), r.listener, s))
		r.listener.SetCreateFault(nil)
		waitForConfirmedSave(t, r.listener, session)
		putLower(t, r)
		silent = noAnswerWithin(savedStartAnswerWait, r.reads)
		requireUnknown(t, r, silent, s, "the first try after it")
		requireUnknown(t, r, silent, s, "the second try after it")
		if start, err := restartWithin(t, inTime, r.listener, s, "the try whose reads are answered"); err != nil || start.StartSeq != 1 {
			t.Fatalf("the try whose reads are answered = %+v, %v; want a start at 1, the lowest saved start", start, err)
		}
	})
	t.Run("a saved start still counts as saved after an unknown save", func(t *testing.T) {
		t.Parallel()
		r := newSilentStore(t, session)
		s := leaveUnseenMessage(t, r.owner, r.listener, session, true)
		r.listener.SetDeleteSendFault(failCall)
		requireCut(t, startRestart(testwait.Context(t), r.listener, s))
		r.listener.SetDeleteSendFault(nil)
		requireUnknownSaveKeepsTheConsumer(t, noAnswerWithin(savedStartAnswerWait, r.writes), r.listener, s, "the restart whose save got no answer")
		leaveNoConsumer(t, r)
		requireUnknown(t, r, noAnswerWithin(savedStartAnswerWait, r.reads), s, "the try after another listener's delete")
	})
	t.Run("a saved start goes on at the first unknown read after two unknown saves", func(t *testing.T) {
		t.Parallel()
		r := newSilentStore(t, session)
		s := leaveUnseenMessage(t, r.owner, r.listener, session, true)
		r.listener.SetDeleteSendFault(failCall)
		requireCut(t, startRestart(testwait.Context(t), r.listener, s))
		r.listener.SetDeleteSendFault(nil)
		requireSaved(t, r.kv, session, thisListener, s.unseen)
		silent := noAnswerWithin(savedStartAnswerWait, r.writes)
		requireUnknownSaveKeepsTheConsumer(t, silent, r.listener, s, "the first restart after it")
		requireUnknownSaveKeepsTheConsumer(t, silent, r.listener, s, "the second restart after it")
		leaveNoConsumer(t, r)
		requireRestartServes(t, noAnswerWithin(savedStartAnswerWait, r.reads), r.listener, s, "the try whose read is the third unknown answer in a row")
	})
	t.Run("a saved start whose clear got no answer counts as never saved", func(t *testing.T) {
		t.Parallel()
		r := newSilentStore(t, session)
		s := newCutSession(session)
		if _, err := r.listener.Ensure(testwait.Context(t), session, s.filters, 0); err != nil {
			t.Fatalf("ensure: %v", err)
		}
		pull := pullSession(t, r.listener, session)
		s.unseen = publishStored(t, r.owner, s.agent, "finished late")
		late := requireNext(t, pull, s.unseen, "the message that the session finishes late")
		pull.Stop()
		waitForOwedAndNoRequest(t, r.owner, r.listener, session, 1)
		r.listener.SetDeleteSendFault(failCall)
		requireCut(t, startRestart(testwait.Context(t), r.listener, s))
		r.listener.SetDeleteSendFault(nil)
		requireSaved(t, r.kv, session, thisListener, s.unseen)
		if err := late.Ack(); err != nil {
			t.Fatalf("ack the late message: %v", err)
		}
		waitForOwedAndNoRequest(t, r.owner, r.listener, session, 0)
		if start, err := restartWithin(t, inTime, r.listener, s, "the restart with nothing waiting"); err != nil || start.Created {
			t.Fatalf("control: the restart with nothing waiting = %+v, %v; want the consumer kept", start, err)
		}
		held := heldClock(r.listener)
		due := held.Now().Add(SavedStartClearAfter)
		held.AwaitArmedAt(t, "the clear of the saved start", due)
		r.writes.Arm(1)
		cleared := held.StartMove("the clear", due)
		waitUntil(t, "the clear to be sent", func() (bool, string) { return r.writes.Sent() == 1, "" })
		held.Advance(savedStartAnswerWait)
		cleared(t)

		owed := publishStored(t, r.owner, s.agent, "owed after the clear")
		pull = pullSession(t, r.listener, session)
		requireNext(t, pull, owed, "the message the relay holds back")
		pull.Stop()
		waitForOwedAndNoRequest(t, r.owner, r.listener, session, 1)
		requireUnknownSaveKeepsTheConsumer(t, noAnswerWithin(savedStartAnswerWait, r.writes), r.listener, s, "the restart whose save got no answer")
		leaveNoConsumer(t, r)
		if start, err := restartWithin(t, noAnswerWithin(savedStartAnswerWait, r.reads), r.listener, s, "the try after another listener's delete"); err != nil || !start.Created {
			t.Fatalf("the try whose read got no answer = %+v, %v; want it to go on from memory at once", start, err)
		}
	})
	t.Run("a start that was never saved goes on at the first unknown read", func(t *testing.T) {
		t.Parallel()
		r := newSilentStore(t, session)
		s := leaveUnseenMessage(t, r.owner, r.listener, session, true)
		silent := noAnswerWithin(savedStartAnswerWait, r.writes)
		requireUnknownSaveKeepsTheConsumer(t, silent, r.listener, s, "the first restart")
		requireUnknownSaveKeepsTheConsumer(t, silent, r.listener, s, "the second restart")
		r.listener.SetCreateFault(failCall)
		r.writes.Arm(1)
		if _, err := restartWithin(t, inTime, r.listener, s, "the third restart"); !errors.Is(err, errCut) {
			t.Fatalf("control: the third restart ended with %v, want it cut at its create", err)
		}
		requireNoConsumer(t, r.listener, session)
		requireCut(t, startRestart(testwait.Context(t), r.listener, s))
		r.listener.SetCreateFault(nil)
		requireRestartServes(t, noAnswerWithin(savedStartAnswerWait, r.reads), r.listener, s, "the try after one known answer and one unknown read")
	})
	t.Run("a start that was never saved goes on without the resume record too", func(t *testing.T) {
		t.Parallel()
		r := newSilentStore(t, session)
		s := leaveUnseenMessage(t, r.owner, r.listener, session, true)
		requireUnknownSaveKeepsTheConsumer(t, noAnswerWithin(savedStartAnswerWait, r.writes), r.listener, s, "the restart whose save got no answer")
		leaveNoConsumer(t, r)
		requireRestartServes(t, noAnswerWithin(savedStartAnswerWait, r.records, r.reads), r.listener, s, "the try after another listener's delete")
	})
	t.Run("the start that an accepted registration was answered goes on", func(t *testing.T) {
		t.Parallel()
		r := newSilentStore(t, session)
		s := leaveUnseenMessage(t, r.owner, r.listener, session, true)
		leaveNoConsumer(t, r)
		var create *SessionConsumerCreate
		err := noAnswerWithin(savedStartAnswerWait, r.records, r.reads)(t, r.listener, "the registration", func(ctx context.Context) (err error) {
			_, create, err = r.listener.Prepare(ctx, session, s.filters, s.resume, s.unseen, false)
			return err
		})
		if err != nil || create == nil || create.Start.StartSeq != s.unseen {
			t.Fatalf("the registration after one whose create failed planned %+v, %v; want a create at %d", create, err, s.unseen)
		}
	})
	t.Run("a repair goes on from the start of the session's entry", func(t *testing.T) {
		t.Parallel()
		r := newSilentStore(t, session)
		s := leaveUnseenMessage(t, r.owner, r.listener, session, true)
		leaveNoConsumer(t, r)
		var made SessionConsumerStart
		repair := func(ctx context.Context) (err error) {
			made, err = r.listener.Ensure(ctx, session, s.filters, s.unseen)
			return err
		}
		if err := noAnswerWithin(restartTimeLimit, r.records)(t, r.listener, "the repair", repair); err == nil {
			t.Fatalf("the repair whose read of the resume record got no answer = %+v, want an error", made)
		}
		requireNoConsumer(t, r.listener, session)
		if err := noAnswerWithin(savedStartAnswerWait, r.reads)(t, r.listener, "the repair", repair); err != nil || made.StartSeq != s.unseen {
			t.Fatalf("the repair whose read of the store got no answer = %+v, %v; want a start at %d", made, err, s.unseen)
		}
	})
	t.Run("a repair waits for the resume record past the limit of the store", func(t *testing.T) {
		t.Parallel()
		r := newSilentStore(t, session)
		s := leaveUnseenMessage(t, r.owner, r.listener, session, true)
		leaveNoConsumer(t, r)
		storeResumeRecord(t, r.owner, r.listener, session, 0)
		release := make(chan struct{})
		r.records.HoldNext(release)
		var made SessionConsumerStart
		ended := startOnItsClock(t, r.listener, func(ctx context.Context) (err error) {
			made, err = r.listener.Ensure(ctx, session, s.filters, s.unseen)
			return err
		})
		testnats.AwaitSent(t, r.records, 1, "the repair", ended)
		heldClock(r.listener).Advance(savedStartAnswerWait * 3 / 2)
		close(release)
		if err := testwait.Receive(t, "the end of the repair", ended); err != nil || made.StartSeq != 1 {
			t.Fatalf("the repair whose resume record came late = %+v, %v; want a start at 1, after the record's floor", made, err)
		}
	})
	t.Run("a create with no start in memory waits for the store each time", func(t *testing.T) {
		t.Parallel()
		r := newSilentStore(t, session)
		s := leaveUnseenMessage(t, r.owner, r.listener, session, true)
		leaveNoConsumer(t, r)
		putLower(t, r)
		register := func(ctx context.Context) error { return registerCutSession(ctx, r.listener, s) }
		for try := range 4 {
			answered := try % 2
			r.reads.PassThenDrop(answered, 1)
			ended := startOnItsClock(t, r.listener, register)
			testnats.AwaitSent(t, r.reads, answered+1, "the registration", ended)
			heldClock(r.listener).Advance(restartTimeLimit)
			if err := testwait.Receive(t, "the end of the registration", ended); !errors.Is(err, ErrStartStoreUnknown) {
				t.Fatalf("registration %d = %v, want ErrStartStoreUnknown", try+1, err)
			}
			requireNoConsumer(t, r.listener, session)
		}
		if err := inTime(t, r.listener, "the registration", register); err != nil {
			t.Fatalf("the registration whose reads are answered: %v", err)
		}
		if got := consumerInfo(t, r.listener, session).Config.OptStartSeq; got != 1 {
			t.Fatalf("the consumer starts at %d, want 1, the lowest saved start", got)
		}
	})
}

func TestARegistrationWaitsForAStoreThatAnswersLate(t *testing.T) {
	t.Parallel()
	const session, late = "ses_late_store", savedStartAnswerWait * 3 / 2
	for _, call := range []string{"STREAM.INFO", "STREAM.MSG.GET"} {
		t.Run(call, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			relay := testnats.StartUnansweredRelayOn(t, uri, jsAPI(call, savedStartStream))
			owner, first := restartClients(t, []string{uri}, []string{uri})
			kv := startStoreKV(t, owner, first)
			s := leaveUnseenMessage(t, owner, first, session, true)
			state := streamStateOf(t, first)
			putStart(t, kv, session, "another-listener", savedStart{Start: s.unseen, StreamID: state.id, LastSeq: state.lastSeq})
			if err := owner.JS().DeleteConsumer(Stream, fixedName(t, session)); err != nil {
				t.Fatalf("leave the session no consumer: %v", err)
			}
			registering := restartingListener(t, []string{relay.URL()})
			release := make(chan struct{})
			relay.HoldNext(release)
			ctx, cancel := limitedOnItsClock(t, registering, registrationReadLimit)
			defer cancel()
			ended := make(chan error, 1)
			go func() { ended <- registerCutSession(ctx, registering, s) }()
			testnats.AwaitSent(t, relay, 1, "the registration", ended)
			heldClock(registering).Advance(late)
			close(release)
			if err := testwait.Receive(t, "the end of the registration", ended); err != nil {
				t.Fatalf("the registration whose store answered after %s: %v", late, err)
			}
			if got := consumerInfo(t, registering, session).Config.OptStartSeq; got != s.unseen {
				t.Fatalf("the consumer starts at %d, want the saved start %d", got, s.unseen)
			}
		})
	}
}

func limitedAsShown(t *testing.T, held *clocktest.Fake, limit time.Duration) (context.Context, context.CancelFunc) {
	t.Helper()
	limited, cancel := held.WithTimeout(testwait.Context(t), limit)
	return shownLimit{limited, held.Now().Add(limit)}, cancel
}

func listenerOnASlowHub(t *testing.T, uri, sessionID string, each time.Duration) *SessionConsumers {
	t.Helper()
	name := fixedName(t, sessionID)
	held := movedAtTheGiveUp(t, clocktest.New(time.Now().Add(24*time.Hour)))
	for _, subject := range []string{
		consumerAPI("INFO", name), consumerAPI("DELETE", name), consumerAPI("CREATE", name), streamInfoSubject, storedMessageAPI,
		jsAPI("STREAM.INFO", savedStartStream), jsAPI("STREAM.MSG.GET", savedStartStream), savedStartKeys(sessionID) + thisListener,
	} {
		uri = testnats.StartPublishRewriteRelayOn(t, uri, subject, func(data []byte) ([]byte, error) {
			held.Advance(each)
			return data, nil
		}).URL()
	}
	return savingListener(t, []string{uri}, WithClock(held))
}

func TestAHubThatTakesOverASecondLeavesTheCreateItsTime(t *testing.T) {
	t.Parallel()
	const session, each = "ses_hub_over_a_second", 1200 * time.Millisecond
	for _, later := range []bool{false, true} {
		name := "the third restart"
		if later {
			name = "a later try with a start in memory, beside three saved starts"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			consumer := fixedName(t, session)
			held := movedAtTheGiveUp(t, clocktest.New(time.Now().Add(24*time.Hour)))
			var slow atomic.Bool
			var streamReads atomic.Int32
			url := uri
			for _, subject := range []string{consumerAPI("INFO", consumer), consumerAPI("DELETE", consumer), consumerAPI("CREATE", consumer), streamInfoSubject} {
				url = testnats.StartPublishRewriteRelayOn(t, url, subject, func(data []byte) ([]byte, error) {
					besideTheLookup := subject == streamInfoSubject && slow.Load() && streamReads.Add(1)%2 == 1
					if slow.Load() && !besideTheLookup {
						held.Advance(each)
					}
					return data, nil
				}).URL()
			}
			writes := testnats.StartUnansweredRelayOn(t, url, savedStartKeys(session)+thisListener)
			reads := testnats.StartUnansweredRelayOn(t, writes.URL(), jsAPI("STREAM.MSG.GET", savedStartStream))
			records := testnats.StartUnansweredRelayOn(t, reads.URL(), storedMessageAPI)
			owner, _ := restartClients(t, []string{uri}, []string{uri})
			listener := savingListener(t, []string{records.URL()}, WithClock(held))
			kv := startStoreKV(t, owner, listener)
			s := leaveUnseenMessage(t, owner, listener, session, true)
			silent := noAnswerWithin(savedStartAnswerWait, writes)
			requireUnknownSaveKeepsTheConsumer(t, silent, listener, s, "the first restart")
			requireUnknownSaveKeepsTheConsumer(t, silent, listener, s, "the second restart")

			var made SessionConsumerStart
			try := func() <-chan error {
				ctx, cancel := limitedAsShown(t, held, restartTimeLimit)
				t.Cleanup(cancel)
				slow.Store(true)
				ended := make(chan error, 1)
				go func() {
					var err error
					made, err = listener.RestartAtFloor(ctx, session, s.filters)
					ended <- err
				}()
				return ended
			}
			writes.Arm(1)
			if !later {
				if err := testwait.Receive(t, "the end of the third restart", try()); err != nil || made.StartSeq != s.unseen {
					t.Fatalf("the third restart on a hub that takes %s for each answer = %+v, %v; want a start at %d", each, made, err, s.unseen)
				}
				return
			}
			listener.SetCreateFault(failCall)
			if err := testwait.Receive(t, "the end of the third restart", try()); !errors.Is(err, errCut) {
				t.Fatalf("control: the third restart ended with %v, want it cut at its create", err)
			}
			listener.SetCreateFault(nil)
			state := streamStateOf(t, listener)
			streamReads.Store(0)
			for _, other := range []string{"first", "second", "third"} {
				putStart(t, kv, session, other, savedStart{Start: s.unseen, StreamID: state.id, LastSeq: state.lastSeq})
			}
			records.Arm(1)
			reads.Arm(1)
			ended := try()
			testnats.AwaitSent(t, records, 1, "the later try", ended)
			held.Advance(savedStartAnswerWait)
			testnats.AwaitSent(t, reads, 1, "the later try", ended)
			held.Advance((restartTimeLimit-2*each)/2 - savedStartAnswerWait)
			if err := testwait.Receive(t, "the end of the later try", ended); err != nil || made.StartSeq != s.unseen {
				t.Fatalf("the later try on a hub that takes %s for each answer = %+v, %v; want a start at %d", each, made, err, s.unseen)
			}
		})
	}
}

func TestAHubThatAnswersEachCallLateIsServed(t *testing.T) {
	t.Parallel()
	const session, each = "ses_slow_hub", 400 * time.Millisecond
	uri := testnats.URL(t)
	name := fixedName(t, session)
	owner, first := restartClients(t, []string{uri}, []string{uri})
	kv := startStoreKV(t, owner, first)
	slow := listenerOnASlowHub(t, uri, session, each)
	held := heldClock(slow)
	s := leaveUnseenMessage(t, owner, first, session, true)
	state := streamStateOf(t, first)
	putStart(t, kv, session, "another-listener", savedStart{Start: s.unseen, StreamID: state.id, LastSeq: state.lastSeq})
	if err := owner.JS().DeleteConsumer(Stream, name); err != nil {
		t.Fatalf("leave the session no consumer: %v", err)
	}
	within := func(limit time.Duration, what string, call func(context.Context) error) {
		t.Helper()
		began := held.Now()
		ctx, cancel := limitedAsShown(t, held, limit)
		defer cancel()
		if err := call(ctx); err != nil {
			t.Fatalf("%s took %s of its %s: %v", what, held.Now().Sub(began), limit, err)
		}
		t.Logf("%s took %s of its %s", what, held.Now().Sub(began), limit)
	}
	restart := func(ctx context.Context) error {
		_, err := slow.RestartAtFloor(ctx, session, s.filters)
		return err
	}
	owed := func(messages int) {
		t.Helper()
		pull := pullSession(t, first, session)
		requireNext(t, pull, s.unseen, "the message the session never saw")
		pull.Stop()
		waitForOwedAndNoRequest(t, owner, first, session, messages)
	}
	within(registrationReadLimit, "the registration beside a saved start", func(ctx context.Context) error { return registerCutSession(ctx, slow, s) })
	owed(2)
	within(restartTimeLimit, "the restart that saves its start", restart)
	owed(2)
	slow.SetCreateFault(failCall)
	cutting, cancel := limitedAsShown(t, held, restartTimeLimit)
	defer cancel()
	if err := restart(cutting); !errors.Is(err, errCut) {
		t.Fatalf("control: the restart ended with %v, want it cut at its create", err)
	}
	slow.SetCreateFault(nil)
	within(restartTimeLimit, "the try with a start in memory", restart)
	owed(2)
}

func TestADeregistrationNeverWaitsForTheStore(t *testing.T) {
	t.Parallel()
	const session = "ses_unknown_delete"
	for _, tc := range []struct {
		name          string
		lower, silent bool
	}{
		{name: "its start is the lowest"},
		{name: "another listener saved a lower start", lower: true},
		{name: "its read of the resume record gets no answer", silent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newSilentStore(t, session)
			s := leaveUnseenMessage(t, r.owner, r.listener, session, true)
			silent := noAnswerWithin(savedStartAnswerWait, r.writes)
			requireUnknownSaveKeepsTheConsumer(t, silent, r.listener, s, "the first restart")
			requireUnknownSaveKeepsTheConsumer(t, silent, r.listener, s, "the second restart")
			r.listener.SetCreateFault(failCall)
			r.writes.Arm(1)
			if _, err := restartWithin(t, inTime, r.listener, s, "the third restart"); !errors.Is(err, errCut) {
				t.Fatalf("control: the third restart ended with %v, want it cut at its create", err)
			}
			want := s.unseen
			if tc.lower {
				state := streamStateOf(t, r.listener)
				want = s.unseen - 1
				putStart(t, r.kv, session, "another-listener", savedStart{Start: want, StreamID: state.id, LastSeq: state.lastSeq})
			}
			r.reads.Arm(100)
			answers := storeAnswers(inTime)
			if tc.silent {
				answers = noAnswerWithin(savedStartAnswerWait, r.records)
			}
			var gone SessionConsumerDelete
			err := answers(t, r.listener, "the deregistration", func(ctx context.Context) (err error) {
				gone, err = r.listener.Delete(ctx, session, nil)
				return err
			})
			if err != nil || gone.Deleted || gone.Floor != s.unseen-1 {
				t.Fatalf("the deregistration while the store answers nothing = %+v, %v; want the floor %d stored", gone, err, s.unseen-1)
			}
			r.listener.Close()

			following := restartingListener(t, []string{r.uri})
			if err := registerCutSession(testwait.Context(t), following, s); err != nil {
				t.Fatalf("the next listener's registration: %v", err)
			}
			if got := consumerInfo(t, following, session).Config.OptStartSeq; got != want {
				t.Fatalf("the next listener's consumer starts at %d, want %d", got, want)
			}
		})
	}
}

func TestAListenerStartsAndServesWhileItsStoreAnswersNothing(t *testing.T) {
	t.Parallel()
	const session = "ses_silent_start"
	uri := testnats.URL(t)
	owner, before := restartClients(t, []string{uri}, []string{uri})
	s := newCutSession(session)
	if _, err := before.Ensure(testwait.Context(t), session, s.filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	before.Close()
	url := uri
	for _, subject := range []string{jsAPI("STREAM.INFO", savedStartStream), jsAPI("STREAM.CREATE", savedStartStream), jsAPI("STREAM.MSG.GET", savedStartStream)} {
		relay := testnats.StartUnansweredRelayOn(t, url, subject)
		relay.Arm(1000)
		url = relay.URL()
	}
	listener := restartingListener(t, []string{url})
	if err := limitPassed(t, listener, "the control's read", func(ctx context.Context) error {
		limited, cancel := heldClock(listener).WithTimeout(ctx, savedStartAnswerWait)
		defer cancel()
		return listener.starts.find(limited, false)
	}); !errors.Is(err, ErrStartStoreUnknown) {
		t.Fatalf("control: the lookup of the store = %v, want no answer", err)
	}
	if start, err := restartWithin(t, inTime, listener, s, "the relay start"); err != nil || start.Created {
		t.Fatalf("the relay start of a session whose consumer stands = %+v, %v; want it kept", start, err)
	}
	seq := publishStored(t, owner, s.topic, "after the start")
	requireNext(t, pullSession(t, listener, session), seq, "the session's next message")
}

func TestAnUnfitStoreIsNotUsed(t *testing.T) {
	t.Parallel()
	const session = "ses_unfit_store"
	for _, tc := range []struct {
		name    string
		age     time.Duration
		history uint8
	}{
		{"its records go too early", time.Hour, 1},
		{"it keeps two values for each key", SavedStartAge, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
			if err != nil {
				t.Fatalf("connect the stream's owner: %v", err)
			}
			t.Cleanup(func() { closeClient(t, owner) })
			if _, err := owner.JS().CreateKeyValue(&natsgo.KeyValueConfig{Bucket: ConsumerRepairsBucket, TTL: tc.age, History: tc.history}); err != nil {
				t.Fatalf("make the unfit store: %v", err)
			}
			logs := captureLogs()
			consumers := loggingListener(t, []string{uri}, logs.logger)
			kv := startStoreKV(t, owner, consumers)
			s := leaveUnseenMessage(t, owner, consumers, session, true)
			requireRestartServes(t, inTime, consumers, s, "the restart beside an unfit store")
			if keys, err := kv.Keys(); !errors.Is(err, natsgo.ErrNoKeysFound) {
				t.Errorf("the unfit store holds %v (%v), want nothing", keys, err)
			}
			state := streamStateOf(t, consumers)
			putStart(t, kv, session, "another-listener", savedStart{Start: 1, StreamID: state.id, LastSeq: state.lastSeq})
			if err := owner.JS().DeleteConsumer(Stream, fixedName(t, session)); err != nil {
				t.Fatalf("leave the session no consumer: %v", err)
			}
			if err := registerCutSession(testwait.Context(t), consumers, s); err != nil {
				t.Fatalf("the registration beside an unfit store: %v", err)
			}
			if got := consumerInfo(t, consumers, session).Config.OptStartSeq; got != s.resume {
				t.Errorf("the registration beside an unfit store made the consumer at %d, want %d, the start it asked for", got, s.resume)
			}
			if lines := strings.Count(logs.String(), "the store of saved starts is not used"); lines != 1 {
				t.Errorf("the listener logged %d times that it does not use the store, want once", lines)
			}
		})
	}
}

func TestTheFreshNamesWriteNoSavedStart(t *testing.T) {
	t.Parallel()
	const session = "ses_fresh_saves_nothing"
	owner, consumers, _ := freshSessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	filters := []string{contracts.LegacyAgentSubject(session)}
	start, err := consumers.Ensure(ctx, session, filters, 0)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	unseen := publishStored(t, owner, filters[0], "unseen")
	pull := pullSessionNamed(t, consumers, session, start.Name)
	requireNext(t, pull, unseen, "the message the relay holds back")
	pull.Stop()
	restarted, err := consumers.RestartAtFloor(ctx, session, filters)
	if err != nil || restarted.Name == start.Name || restarted.StartSeq != unseen {
		t.Fatalf("control: the restart = %+v, %v; want a fresh name at %d", restarted, err, unseen)
	}
	if _, err := owner.JS().StreamInfo(savedStartStream); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("the store after a restart with fresh names: %v, want none", err)
	}
}
