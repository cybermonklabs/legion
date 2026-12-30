package main

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
	conn := testnats.Connect(t, relay.URL())
	start := time.Unix(1_800_000_000, 0)
	fake := clocktest.New(start)
	logs := &lockedBuffer{}
	list := newPrivateProjects(func() *natsgo.Conn { return conn }, logging.NewWithWriter("test", logs))
	list.now, list.clock = fake.Now, fake
	list.refresh(t.Context())
	if _, readable := list.currentWithin(wakeListAge); !readable {
		t.Fatalf("the listener holds no list after its first read:\n%s", logs.String())
	}

	ticks, ended := make(chan time.Time), make(chan struct{})
	ctx, stop := context.WithCancel(t.Context())
	go func() {
		defer close(ended)
		list.run(ctx, ticks)
	}()
	t.Cleanup(func() {
		stop()
		<-ended
	})
	begin := func(what string, last time.Time) (began, limit time.Time) {
		t.Helper()
		if due := last.Add(privateProjectsRefresh); fake.Now().Before(due) {
			fake.Set(due)
		}
		began = fake.Now()
		select {
		case ticks <- began:
		case <-testwait.Context(t).Done():
			t.Fatalf("the loop did not begin %s", what)
		}
		return began, fake.AwaitArmed(t, "the limit of "+what, 1)[0]
	}
	awaitListFrom := func(what string, began time.Time) {
		t.Helper()
		testwait.Until(t, what, func() (time.Time, bool) {
			readAt := list.view.Load().readAt
			return readAt, readAt.Equal(began)
		})
	}

	answer := make(chan struct{})
	relay.HoldNext(answer)
	listed, limit := begin("a read that is answered at the end of its limit", start)
	fake.Set(limit.Add(-time.Nanosecond))
	close(answer)
	awaitListFrom("the list of the late answer", listed)

	relay.Arm(math.MaxInt)
	lost, limit := begin("a read with no answer", listed)
	fake.Set(limit)
	testwait.Until(t, "the read with no answer to end", func() (string, bool) {
		said := logs.String()
		return said, strings.Contains(said, "listener could not read the private projects")
	})

	answer = make(chan struct{})
	relay.HoldNext(answer)
	next, limit := begin("the read after it", lost)
	fake.Set(limit.Add(-time.Nanosecond))
	if _, readable := list.currentWithin(wakeListAge); !readable {
		t.Errorf("the read after one with no answer can end when the list is %s old, and wakes need one of at most %s", fake.Now().Sub(listed), wakeListAge)
	}
	close(answer)
	awaitListFrom("the list of the read after it", next)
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
