package main

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type listReads struct {
	list  *privateProjects
	clock *clocktest.Fake
	logs  *lockedBuffer
	ticks chan time.Time
	began time.Time
}

func startListReads(t *testing.T, conn *natsgo.Conn) *listReads {
	t.Helper()
	start := time.Unix(1_800_000_000, 0)
	reads := &listReads{clock: clocktest.New(start), logs: &lockedBuffer{}, ticks: make(chan time.Time), began: start}
	reads.list = newPrivateProjects(func() *natsgo.Conn { return conn }, logging.NewWithWriter("test", reads.logs))
	reads.list.now, reads.list.clock = reads.clock.Now, reads.clock
	reads.list.refresh(t.Context())
	if _, readable := reads.list.currentWithin(wakeListAge); !readable {
		t.Fatalf("the listener holds no list after its first read:\n%s", reads.logs.String())
	}
	ended := make(chan struct{})
	ctx, stop := context.WithCancel(t.Context())
	go func() {
		defer close(ended)
		reads.list.run(ctx, reads.ticks)
	}()
	t.Cleanup(func() {
		stop()
		<-ended
	})
	return reads
}

func (r *listReads) begin(t *testing.T, what string) (began time.Time) {
	t.Helper()
	if due := r.began.Add(privateProjectsRefresh); r.clock.Now().Before(due) {
		r.clock.Set(due)
	}
	r.began = r.clock.Now()
	select {
	case r.ticks <- r.began:
	case <-testwait.Context(t).Done():
		t.Fatalf("the loop did not begin %s", what)
	}
	return r.began
}

func (r *listReads) end(t *testing.T, what string) (failing bool) {
	t.Helper()
	testwait.Returns(t, what+" to end", func() {
		r.list.mu.Lock()
		defer r.list.mu.Unlock()
		failing = r.list.failing
	})
	return failing
}

func awaitAsked(t *testing.T, what string, relay *testnats.UnansweredRelay) {
	t.Helper()
	testwait.Until(t, "the hub to be asked for "+what, func() (int, bool) {
		sent := relay.Sent()
		return sent, sent > 0
	})
}

func TestAReadOfTheListWithNoAnswerLeavesTimeForTheNextOneBeforeTheWakesStop(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := createSyncedBucket(t, js).Put("PRIV", []byte("private")); err != nil {
		t.Fatal(err)
	}
	relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO.KV_"+bus.PrivateProjectsBucket)
	reads := startListReads(t, testnats.Connect(t, relay.URL()))
	limitOf := func(what string) time.Time {
		t.Helper()
		awaitAsked(t, what, relay)
		return reads.clock.AwaitArmed(t, "the limit of "+what, 1)[0]
	}
	awaitListFrom := func(what string, began time.Time) {
		t.Helper()
		testwait.Until(t, what, func() (time.Time, bool) {
			readAt := reads.list.view.Load().readAt
			return readAt, readAt.Equal(began)
		})
	}

	answer := make(chan struct{})
	relay.HoldNext(answer)
	const late = "a read that is answered at the end of its limit"
	listed := reads.begin(t, late)
	reads.clock.Set(limitOf(late).Add(-time.Nanosecond))
	close(answer)
	awaitListFrom("the list of the late answer", listed)
	reads.end(t, late)

	relay.Arm(math.MaxInt)
	const lost = "a read with no answer"
	reads.begin(t, lost)
	reads.clock.Set(limitOf(lost))
	if failing := reads.end(t, lost); !failing {
		t.Fatalf("a read that got no answer in its limit did not fail:\n%s", reads.logs.String())
	}

	answer = make(chan struct{})
	relay.HoldNext(answer)
	const after = "the read after it"
	next := reads.begin(t, after)
	reads.clock.Set(limitOf(after).Add(-time.Nanosecond))
	if _, readable := reads.list.currentWithin(wakeListAge); !readable {
		t.Errorf("the read after one with no answer can end when the list is %s old, and wakes need one of at most %s", reads.clock.Now().Sub(listed), wakeListAge)
	}
	close(answer)
	awaitListFrom("the list of the read after it", next)
}

func TestAHubThatAnswersEachQuestionSlowlyStillGivesANewList(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	bucket, stream := createSyncedBucket(t, js), "KV_"+bus.PrivateProjectsBucket
	keys := testnats.StartUnansweredSubjectInfoRelayOn(t, url, stream, testnats.KVSubject(bus.PrivateProjectsBucket, ">"))
	entries := testnats.StartUnansweredRelayOn(t, keys.URL(), "$JS.API.STREAM.MSG.GET."+stream)
	reads := startListReads(t, testnats.Connect(t, entries.URL()))
	if _, err := bucket.Put("PRIV", []byte("private")); err != nil {
		t.Fatal(err)
	}

	keys.Arm(math.MaxInt)
	const lost = "a listing whose keys the hub does not give"
	reads.begin(t, lost)
	awaitAsked(t, "the keys", keys)
	reads.clock.Advance(privateProjectsReadLimit)
	if failing := reads.end(t, lost); !failing {
		t.Fatalf("a listing with an unanswered question did not fail after %s:\n%s", privateProjectsReadLimit, reads.logs.String())
	}

	keysAnswer, entryAnswer := make(chan struct{}), make(chan struct{})
	keys.HoldNext(keysAnswer)
	entries.HoldNext(entryAnswer)
	const slow = "a listing with slow answers"
	began := reads.begin(t, slow)
	awaitAsked(t, "the keys", keys)
	reads.clock.Advance(privateProjectsReadLimit - time.Nanosecond)
	close(keysAnswer)
	awaitAsked(t, "the entries", entries)
	reads.clock.Advance(privateProjectsReadLimit - time.Nanosecond)
	close(entryAnswer)
	failing := reads.end(t, slow)
	if projects, readable := reads.list.currentWithin(wakeListAge); failing || !readable || !slices.Equal(projects, []string{"PRIV"}) {
		t.Errorf("after a listing that took %s of answers within %s each, the listener holds the list %v for its wakes (readable %t), want PRIV:\n%s",
			reads.clock.Now().Sub(began), privateProjectsReadLimit, projects, readable, reads.logs.String())
	}
}

func TestAHubThatAnswersEachQuestionOfTheOpeningSlowlyStillGivesAList(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO.KV_"+bus.PrivateProjectsBucket)
	reads := startListReads(t, testnats.Connect(t, relay.URL()))
	if reads.list.absent() != 1 {
		t.Fatalf("precondition: the listener found a bucket before one was made:\n%s", reads.logs.String())
	}
	if _, err := createSyncedBucket(t, js).Put("PRIV", []byte("private")); err != nil {
		t.Fatal(err)
	}

	relay.PassThenDrop(1, math.MaxInt)
	const lost = "an opening whose second question gets no answer"
	asked := reads.begin(t, lost)
	testwait.Until(t, "the hub to be asked the second question of the opening", func() (int, bool) {
		sent := relay.Sent()
		return sent, sent > 1
	})
	if armed := reads.clock.Armed(); !slices.ContainsFunc(armed, asked.Add(privateProjectsReadLimit).Equal) {
		t.Fatalf("the second question of the opening, asked at %s, has no limit of its own: the clock's timers end at %v", asked, armed)
	}
	reads.clock.Advance(privateProjectsReadLimit)
	if failing := reads.end(t, lost); !failing {
		t.Fatalf("an opening with an unanswered question did not fail after %s:\n%s", privateProjectsReadLimit, reads.logs.String())
	}

	firstAnswer, secondAnswer := make(chan struct{}), make(chan struct{})
	relay.HoldNext(firstAnswer)
	const slow = "an opening with slow answers"
	began := reads.begin(t, slow)
	awaitAsked(t, "the first question of the opening", relay)
	reads.clock.Advance(privateProjectsReadLimit - time.Nanosecond)
	relay.HoldNext(secondAnswer)
	close(firstAnswer)
	awaitAsked(t, "the second question of the opening", relay)
	reads.clock.Advance(privateProjectsReadLimit - time.Nanosecond)
	close(secondAnswer)
	failing := reads.end(t, slow)
	if projects, readable := reads.list.currentWithin(wakeListAge); failing || !readable || !slices.Equal(projects, []string{"PRIV"}) {
		t.Errorf("after an opening that took %s of answers within %s each, the listener holds the list %v for its wakes (readable %t), want PRIV:\n%s",
			reads.clock.Now().Sub(began), privateProjectsReadLimit, projects, readable, reads.logs.String())
	}
}

func TestTheWakeOfAMessageThatFindsNoRoomToWaitIsGivenUpAtItsFirstDelivery(t *testing.T) {
	t.Parallel()
	const waiting, late, waitingEvent = "ses_waiting_follower", "ses_late_follower", "notifications.team.waiting-event"
	rig := newUnlistedWakeRig(t)
	acks := watchAcks(t, rig.url)
	putWakeFollower(t, rig.harness, waiting, waitingEvent, true)
	putWakeFollower(t, rig.harness, late, openEvent, true)
	at := time.Now()
	cfg := rig.cfg()
	cfg.now = func() time.Time { return at }
	handler := durableTestHandler(t, cfg)
	hand := func(seq, delivered uint64) ackRecord {
		t.Helper()
		handStoredAt(t, rig.harness.client, handler, seq, delivered, at)
		return acks.answer(t, storedAtConsumer, seq, delivered)
	}

	held := make([]uint64, undecidedWaitingMax)
	for i := range held {
		held[i] = rig.store(t, listenerTestEnvelope(waitingEvent, fmt.Sprintf("waiting-event-%d", i)))
		if answer := hand(held[i], 1); !answer.waited(heldWakeDelay(1)) {
			t.Fatalf("message %d of %d that may wait was answered %s, want it sent back for %s", i+1, undecidedWaitingMax, answer, heldWakeDelay(1))
		}
	}
	requireUnsentWakes(t, rig.harness, map[string]int64{unsentListUnread: 1})

	if answer := hand(rig.store(t, listenerTestEnvelope(openEvent, "event-with-no-room")), 1); !answer.acknowledged() {
		t.Errorf("the message past the %d that may wait was answered %s, want it acknowledged", undecidedWaitingMax, answer)
	}
	requireUnsentWakes(t, rig.harness, map[string]int64{unsentListUnread: 2, unsentGivenUp: 1})

	rig.list.recordRead(nil, "", rig.list.now())
	if answer := hand(held[0], 2); !answer.acknowledged() {
		t.Errorf("once the list reads, a message that waited was answered %s, want it acknowledged", answer)
	}
	requireWakesOn(t, "the follower of a message that waited", everyWakeOf(t, rig.harness.client, wakeKindFollowed, waiting), bus.LegionWakeTopic)
	requireWakesOn(t, "the follower of the message with no room", everyWakeOf(t, rig.harness.client, wakeKindFollowed, late))

	rig.list.view.Store(nil)
	if answer := hand(rig.store(t, listenerTestEnvelope(openEvent, "event-with-room")), 1); !answer.waited(heldWakeDelay(1)) {
		t.Errorf("a message that comes after one left its place was answered %s, want it sent back for %s", answer, heldWakeDelay(1))
	}
}

func TestOneMessageEndsEachOfItsWakesByItsOwnRule(t *testing.T) {
	t.Parallel()
	const sent, failed, held, refused = "ses_wake_sent", "ses_wake_failed", "ses_wake_held", "ses_wake_refused"
	for _, row := range []struct {
		name      string
		delivered uint64
		last      bool
	}{
		{"the wakes that did not go out go at its next deliveries", 1, false},
		{"at its last delivery they are given up", consumerMaxDeliver, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateWakeRig(t, vaultedKey)
			acks := watchAcks(t, rig.url)
			for _, follower := range []string{sent, failed, held} {
				rig.agentInside(t, follower)
			}
			rig.agentOf(t, refused, wakeRowProject)
			for _, follower := range []string{sent, failed, held, refused} {
				putWakeFollower(t, rig.harness, follower, vaultedEvent, true)
			}
			entries, err := rig.harness.client.JS().KeyValue(bus.LegionAgentBucket)
			if err != nil {
				t.Fatalf("open the legion agent bucket: %v", err)
			}
			entry, err := entries.Get("session." + held)
			if err != nil {
				t.Fatalf("read %s's entry: %v", held, err)
			}
			writeHeldEntry := func(value []byte) {
				t.Helper()
				if _, err := entries.Put("session."+held, value); err != nil {
					t.Fatalf("write %s's entry: %v", held, err)
				}
			}
			writeHeldEntry([]byte(`{"session_id":`))

			proxy := testnats.StartProxy(t, rig.url)
			client, err := bus.Connect([]string{proxy.URL()}, answeredRequests(t), bus.WithClock(heldToTheGiveUp(t)),
				bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
			if err != nil {
				t.Fatalf("connect through the proxy: %v", err)
			}
			t.Cleanup(client.Close)
			withheld := proxy.Withhold(vaultedWake, failed)

			at := time.Now().Truncate(followedWakeInterval)
			wall, attempt := clocktest.New(at), clocktest.New(time.Unix(0, 0))
			cfg := rig.cfg()
			cfg.client, cfg.clock = client, attempt
			cfg.now = wall.Now
			handler := durableTestHandler(t, cfg)
			seq := rig.store(t, listenerTestEnvelope(vaultedEvent, "event-of-four-followers"))
			hand := func(delivered uint64) {
				t.Helper()
				handStoredAt(t, rig.harness.client, handler, seq, delivered, at)
			}
			published := func() int {
				return strings.Count(rig.harness.logs.Lines("legion wake report published"), "\n")
			}
			requireWoken := func(what string, woken ...string) {
				t.Helper()
				subjects := map[string][]string{}
				for _, follower := range woken {
					subjects[follower] = []string{vaultedWake}
				}
				for _, follower := range []string{sent, failed, held, refused} {
					requireWakesOn(t, what+": "+follower, everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower), subjects[follower]...)
				}
			}

			ended := make(chan struct{})
			go func() {
				defer close(ended)
				hand(row.delivered)
			}()
			testwait.Receive(t, "the publish of the wake that is to fail", withheld.Held())
			testwait.Until(t, "the other three wakes to end", func() ([3]int64, bool) {
				ends := [3]int64{int64(published()), unsentWakesOf(t, rig.harness, unsentSessionUnread), unsentWakesOf(t, rig.harness, unsentProjectsDiffer)}
				return ends, ends == [3]int64{1, 1, 1}
			})
			attempt.Advance(wakeReportAttemptBound())
			testwait.Receive(t, "the delivery to end", ended)
			withheld.Drop()
			answer := acks.answer(t, storedAtConsumer, seq, row.delivered)
			requireWoken("after the first of these deliveries", sent)

			if row.last {
				if !answer.acknowledged() {
					t.Errorf("the last delivery was answered %s, want it acknowledged", answer)
				}
				requireUnsentWakes(t, rig.harness, map[string]int64{unsentSessionUnread: 1, unsentProjectsDiffer: 1, unsentGivenUp: 1})
				if lost := rig.harness.logs.Lines("listener followed-topic wake not stored"); strings.Count(lost, "\n") != 1 || !strings.Contains(lost, failed) {
					t.Errorf("the listener logged these lines of wakes that it could not store, want one that names %s:\n%s", failed, lost)
				}
				return
			}
			if !answer.waited(durableRetryDelay) {
				t.Errorf("a delivery with a failed and a held wake was answered %s, want it sent back for %s", answer, durableRetryDelay)
			}

			wall.Advance(durableRetryDelay)
			hand(2)
			if answer := acks.answer(t, storedAtConsumer, seq, 2); !answer.waited(heldWakeDelay(2)) {
				t.Errorf("a delivery with a held wake alone was answered %s, want it sent back for %s", answer, heldWakeDelay(2))
			}
			requireWoken("once the failed wake is stored", sent, failed)

			writeHeldEntry(entry.Value())
			wall.Advance(heldWakeDelay(2))
			hand(3)
			if answer := acks.answer(t, storedAtConsumer, seq, 3); !answer.acknowledged() {
				t.Errorf("the delivery that sent the last wake was answered %s, want it acknowledged", answer)
			}
			requireWoken("once the held wake's session reads", sent, failed, held)
			if got := published(); got != 3 {
				t.Errorf("the listener published %d wakes in three deliveries, want each of three once", got)
			}
			requireUnsentWakes(t, rig.harness, map[string]int64{unsentSessionUnread: 1, unsentProjectsDiffer: 1})
		})
	}
}

type silentRegisterRig struct {
	*privateWakeRig
	acks    *ackWatch
	relay   *testnats.UnansweredRelay
	silent  bool
	clock   *clocktest.Fake
	start   time.Time
	handler natsgo.MsgHandler
}

func newSilentRegisterRig(t *testing.T, follower string, private ...string) *silentRegisterRig {
	t.Helper()
	rig := newPrivateWakeRig(t, private...)
	rig.agentInside(t, follower)
	putWakeFollower(t, rig.harness, follower, "notifications.team.>", true)
	relay := testnats.StartUnansweredRelayOn(t, rig.url, "$JS.API.DIRECT.GET.KV_"+bus.LegionAgentBucket+"."+testnats.KVSubject(bus.LegionAgentBucket, "session."+follower))
	rig.deps.handoff.agents = (&noProjectRig{wakeCopiesRig: rig.wakeCopiesRig}).registryOn(t, testnats.Connect(t, relay.URL()))
	start := time.Now().Truncate(followedWakeInterval)
	fake := clocktest.New(start)
	cfg := rig.cfg()
	cfg.clock, cfg.now = fake, fake.Now
	relay.Arm(math.MaxInt)
	return &silentRegisterRig{privateWakeRig: rig, acks: watchAcks(t, rig.url), relay: relay, silent: true, clock: fake, start: start, handler: durableTestHandler(t, cfg)}
}

func (rig *silentRegisterRig) answerAgain() {
	rig.relay.Arm(0)
	rig.silent = false
}

func (rig *silentRegisterRig) event(t *testing.T, name string) uint64 {
	t.Helper()
	return rig.store(t, listenerTestEnvelope("notifications.team."+name, name))
}

func (rig *silentRegisterRig) hand(t *testing.T, seq, delivered uint64) (answer ackRecord, reads int) {
	t.Helper()
	before := rig.relay.Sent()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		handStoredAt(t, rig.harness.client, rig.handler, seq, delivered, rig.start)
	}()
	waits := testwait.Until(t, "the delivery to end or to wait for the register", func() (bool, bool) {
		select {
		case <-ended:
			return false, true
		default:
			return true, rig.silent && rig.relay.Sent() > before
		}
	})
	if waits {
		rig.clock.Advance(legionRegistryReadBound())
	}
	testwait.Receive(t, "the delivery to end", ended)
	return rig.acks.answer(t, storedAtConsumer, seq, delivered), rig.relay.Sent() - before
}

func TestARegisterThatDoesNotAnswerIsAskedOnceInTwoSecondsForAHeldWake(t *testing.T) {
	t.Parallel()
	const follower = "ses_inner_agent"
	rig := newSilentRegisterRig(t, follower, vaultedKey)
	first, second, third := rig.event(t, "first-event"), rig.event(t, "second-event"), rig.event(t, "third-event")
	if answer, reads := rig.hand(t, first, 1); !answer.waited(heldWakeDelay(1)) || reads != 1 {
		t.Fatalf("the first message was answered %s after %d reads of the entry, want it sent back for %s after one", answer, reads, heldWakeDelay(1))
	}
	unreadAt := rig.clock.Now()
	for _, later := range []struct {
		seq   uint64
		after time.Duration
	}{{second, 0}, {third, followedUnreadKept - time.Nanosecond}} {
		rig.clock.Set(unreadAt.Add(later.after))
		if answer, reads := rig.hand(t, later.seq, 1); !answer.waited(heldWakeDelay(1)) || reads != 0 {
			t.Errorf("a message %s after the register gave no answer was answered %s after %d reads of the entry, want it sent back for %s after none", later.after, answer, reads, heldWakeDelay(1))
		}
	}
	requireWakesOn(t, "while the register does not answer", everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower))
	requireUnsentWakes(t, rig.harness, map[string]int64{unsentSessionUnread: 3})

	rig.answerAgain()
	rig.clock.Set(unreadAt.Add(heldWakeDelay(1)))
	if answer, reads := rig.hand(t, first, 2); !answer.acknowledged() || reads != 1 {
		t.Errorf("the first redelivery was answered %s after %d reads of the entry, want it acknowledged after a new one", answer, reads)
	}
	requireWakesOn(t, "at the first redelivery", everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower), vaultedWake)
	rig.clock.Set(unreadAt.Add(time.Minute))
	if answer, reads := rig.hand(t, second, 2); !answer.acknowledged() || reads != 0 {
		t.Errorf("a minute after the entry was read a message was answered %s after %d reads of it, want it acknowledged after none", answer, reads)
	}
}

func TestTheLastDeliveryOfAMessageReadsAgainAnEntryThatAnotherMessageLeftUnread(t *testing.T) {
	t.Parallel()
	const follower = "ses_inner_agent"
	rig := newSilentRegisterRig(t, follower, vaultedKey)
	first, last := rig.event(t, "first-event"), rig.event(t, "last-event")
	if answer, reads := rig.hand(t, first, 1); !answer.waited(heldWakeDelay(1)) || reads != 1 {
		t.Fatalf("the first message was answered %s after %d reads of the entry, want it sent back for %s after one", answer, reads, heldWakeDelay(1))
	}
	rig.answerAgain()
	if answer, reads := rig.hand(t, last, consumerMaxDeliver); !answer.acknowledged() || reads != 1 {
		t.Errorf("the last delivery of another message was answered %s after %d reads of the entry, want it acknowledged after one", answer, reads)
	}
	requireWakesOn(t, "at the last delivery of another message", everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower), vaultedWake)
	requireUnsentWakes(t, rig.harness, map[string]int64{unsentSessionUnread: 1})
}

func waitsForAnotherMessagesWake(delivery uint64) (string, bool) {
	startedBy := fmt.Sprintf(" in goroutine %d\n", delivery)
	for _, trace := range goroutinetest.Traces() {
		header, frames, _ := strings.Cut(trace, "\n")
		blockedIn, _, _ := strings.Cut(frames, "\n")
		if strings.Contains(header, "[chan receive") && strings.Contains(blockedIn, ".reportFollowedWakes.") && strings.Contains(frames, startedBy) {
			return trace, true
		}
	}
	return fmt.Sprintf("no wake that goroutine %d started waits in reportFollowedWakes", delivery), false
}

func TestAWakeThatEndedForOneMessageIsJudgedAgainForTheMessageThatWaitedOnIt(t *testing.T) {
	t.Parallel()
	const follower = "ses_inner_agent"
	inVault := []string{vaultedWake}
	inPublic := []string{bus.LegionWakeTopic, contracts.LegionWakeSubject(vaultedToken)}
	for _, row := range []struct {
		name       string
		byFrame    func(rig *silentRegisterRig, cfg *listenerDeliveryHandlerConfig)
		unanswered bool
		unstored   bool
		ended      error
		wakes      []string
	}{
		{name: "the first is a private project's that the session is no agent of", ended: &unsentWake{reason: unsentProjectsDiffer}, wakes: inVault},
		{name: "the first waits for an entry that the last delivery of the second reads", unanswered: true, ended: &unsentWake{reason: unsentSessionUnread}, wakes: inVault},
		{name: "the first is not stored, at the last delivery of the second", unstored: true, ended: bus.ErrUnacknowledged, wakes: inVault},
		{name: "the session may not read the first", byFrame: func(rig *silentRegisterRig, cfg *listenerDeliveryHandlerConfig) {
			cfg.private, cfg.known = rig.list, rig.known
		}, ended: errFollowerMayNotRead, wakes: inPublic},
		{name: "the first needs a list that the listener cannot read", byFrame: func(rig *silentRegisterRig, cfg *listenerDeliveryHandlerConfig) {
			cfg.private, cfg.known = unreadPrivateList(rig.harness), rig.known
		}, ended: errPrivateProjectsUnknown, wakes: inPublic},
		{name: "the first needs a record that the listener cannot read", byFrame: func(rig *silentRegisterRig, cfg *listenerDeliveryHandlerConfig) {
			cfg.private, cfg.known = rig.list, nil
		}, ended: errSessionUnjudged, wakes: inPublic},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSilentRegisterRig(t, follower, vaultedKey, "PRIV")
			cfg := rig.cfg()
			cfg.clock, cfg.now = rig.clock, rig.clock.Now
			if row.byFrame != nil {
				cfg.wakeStore.private = nil
				row.byFrame(rig, &cfg)
			}
			var withheld *testnats.Withheld
			if row.unstored {
				proxy := testnats.StartProxy(t, rig.url)
				client, err := bus.Connect([]string{proxy.URL()}, answeredRequests(t), bus.WithClock(heldToTheGiveUp(t)),
					bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
				if err != nil {
					t.Fatalf("connect through the proxy: %v", err)
				}
				t.Cleanup(client.Close)
				cfg.client, withheld = client, proxy.Withhold(vaultedWake, follower)
			}
			handler := durableTestHandler(t, cfg)
			hand := func(what string, seq, delivered uint64) (uint64, <-chan struct{}) {
				t.Helper()
				began, ended := make(chan uint64, 1), make(chan struct{}, 1)
				go func() {
					defer func() { ended <- struct{}{} }()
					began <- goroutinetest.ID()
					handStoredAt(t, rig.harness.client, handler, seq, delivered, rig.start)
				}()
				return testwait.Receive(t, what+" to begin", began), ended
			}

			item, delivered := readdressed(t, "mention, the outbox's copy: PRIV's comment", follower), uint64(1)
			item.Topic = openEvent
			if row.unanswered || row.unstored {
				item, delivered = listenerTestEnvelope(openEvent, "first-event"), consumerMaxDeliver
			}
			answer := make(chan struct{})
			if row.unanswered {
				rig.relay.Arm(1)
			} else {
				rig.relay.HoldNext(answer)
			}
			first, second := rig.store(t, item), rig.store(t, listenerTestEnvelope(openEvent, "second-event"))

			_, firstEnded := hand("the first delivery", first, 1)
			awaitAsked(t, "the follower's entry", rig.relay)
			pending, begun := cfg.followedWakes.begin(followedInterval(rig.start), followedWakeKey{session: follower, subject: openEvent})
			if begun {
				t.Fatal("precondition: the first message holds no pending wake while it reads the follower's entry")
			}
			rig.clock.Advance(time.Millisecond)
			secondAt := rig.clock.Now().UnixMilli()
			delivery, secondEnded := hand("the second delivery", second, delivered)
			testwait.UntilBeforeAnswer(t, "the second message to wait for the first one's wake", "the second delivery", secondEnded, func() (string, bool) {
				return waitsForAnotherMessagesWake(delivery)
			})

			if row.unanswered {
				rig.clock.Advance(legionRegistryReadBound())
			}
			close(answer)
			if row.unstored {
				testwait.Receive(t, "the publish of the first message's wake", withheld.Held())
				withheld.Drop()
				rig.clock.Advance(wakeReportAttemptBound())
			}
			testwait.Receive(t, "the first delivery to end", firstEnded)
			testwait.Receive(t, "the second delivery to end", secondEnded)
			<-pending.done
			if pending.err == nil || !strings.Contains(pending.err.Error(), row.ended.Error()) {
				t.Fatalf("precondition: the wake that the second message waited for ended with %v, want %v", pending.err, row.ended)
			}

			copies := everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower)
			requireWakesOn(t, "after both messages", copies, row.wakes...)
			for subject, wakes := range copies {
				for _, wake := range wakes {
					if wake.report.At != secondAt {
						t.Errorf("the wake on %s was raised at %d, want the second message's, at %d", subject, wake.report.At, secondAt)
					}
				}
			}
			published := strings.Count(rig.harness.logs.Lines("legion wake report published"), "\n")
			repeated := strings.Count(rig.harness.logs.Lines("legion wake report was already stored"), "\n")
			if published != 1 || repeated != 0 {
				t.Errorf("the listener published %d wakes and %d repeats of one, want one wake and no repeat", published, repeated)
			}
			if lost := rig.harness.logs.Lines("listener followed-topic wake not stored"); lost != "" {
				t.Errorf("the listener gave up a wake, though the second message's own try stored it:\n%s", lost)
			}
		})
	}
}

func TestAnUnreadEntryIsKeptForItsIntervalWhileNoProjectIsPrivate(t *testing.T) {
	t.Parallel()
	const follower = "ses_inner_agent"
	rig := newSilentRegisterRig(t, follower)
	first, second := rig.event(t, "first-event"), rig.event(t, "second-event")
	if answer, reads := rig.hand(t, first, 1); !answer.acknowledged() || reads != 1 {
		t.Errorf("the first message was answered %s after %d reads of the entry, want it acknowledged after one", answer, reads)
	}
	requireWakesOn(t, "with the entry unread", everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower), bus.LegionWakeTopic)
	rig.clock.Advance(time.Minute)
	if answer, reads := rig.hand(t, second, 1); !answer.acknowledged() || reads != 0 {
		t.Errorf("a minute later a message was answered %s after %d reads of the entry, want it acknowledged after none", answer, reads)
	}
	requireUnsentWakes(t, rig.harness, nil)
}

func TestAWakeForARoleThatNamesAnotherProjectsPrivateIssueIsRefused(t *testing.T) {
	t.Parallel()
	rig := newPrivateWakeRig(t, vaultedKey)
	const issue = "VAULTED-7"
	role := legionclaim.RoleToken(wakeRowProject, issue, "tester")
	if status, body := rig.publishToRole(t, role); status != http.StatusNotFound {
		t.Fatalf("the publish to %s, which no session holds: status %d, body %s; want 404", role, status, body)
	}
	awaitNoWakeInFlight(t, rig.deps.wakes)
	requireUnsentWakes(t, rig.harness, map[string]int64{unsentRoleProjectsDiffer: 1})
	keepWakingCopy(t, rig.cfg(), role)
	raiseKeptRoleWake(testwait.Context(t), rig.cfg(), role, []keptLaneWait{{lane: keptLane{role: role}, from: 1}})
	requireUnsentWakes(t, rig.harness, map[string]int64{unsentRoleProjectsDiffer: 2})
	requireWakesOn(t, role, everyWakeOf(t, rig.harness.client, wakeKindRole, role))

	warned := rig.harness.logs.Lines(privateWakesUnsentLine)
	if warned == "" {
		t.Error("the listener wrote no warning for the wake that it refused")
	}
	for line := range strings.Lines(warned) {
		if !strings.Contains(line, `"reason":"`+unsentRoleProjectsDiffer+`"`) || !strings.Contains(line, `"project":"`+vaultedKey+`"`) {
			t.Errorf("the warning does not name the reason and the private project: %s", line)
		}
		if strings.Contains(strings.ToLower(line), strings.ToLower(issue)) || strings.Contains(line, `"role":`) || strings.Contains(line, `"session":`) {
			t.Errorf("the warning names the role, the session or the issue: %s", line)
		}
	}
	if strings.Contains(strings.ToLower(metricsBody(t, rig.harness)), strings.ToLower(issue)) {
		t.Errorf("the metrics name %s", issue)
	}
	if logged := rig.deps.wakes.store.loggedRole(role); logged != "" {
		t.Errorf("a line about a wake for %s would name the role %q, want none", role, logged)
	}
}
