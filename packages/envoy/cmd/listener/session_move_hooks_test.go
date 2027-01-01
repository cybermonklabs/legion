//go:build testhooks

package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestARequestThatWaitsIsDroppedOnceTheSideIsKnownAgain(t *testing.T) {
	t.Parallel()
	const session = "ses_request_waits"
	for name, leave := range map[string]func(t *testing.T, rig *relayRig, run *relayRun, consumer string){
		"a relay handed over": func(_ *testing.T, _ *relayRig, run *relayRun, _ string) {
			run.requestLeft = time.Now().Add(time.Hour)
		},
		"a relay that found no consumer looks again": func(_ *testing.T, _ *relayRig, run *relayRun, _ string) {
			run.missingUntil = time.Now().Add(time.Hour)
		},
		"a pull ended with its connection": func(t *testing.T, rig *relayRig, run *relayRun, consumer string) {
			pull, err := rig.consumers.Pull(testwait.Context(t), session, consumer, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(pull.Stop)
			if err := rig.consumers.ForceReconnect(); err != nil {
				t.Fatal(err)
			}
			run.lost = pull
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			records := followMoves(t, rig.sessionConsumerRig)
			rig.subscribe(t, consumerRegistration(session, "epoch-1"))
			info, err := rig.consumers.Info(testwait.Context(t), session)
			if err != nil {
				t.Fatal(err)
			}
			conn := testnats.Connect(t, rig.url)
			t.Cleanup(conn.Close)
			if err := conn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+info.Name, conn.NewRespInbox(), []byte(`{"batch":1,"expires":600000000000}`)); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the pull request to wait at the consumer", func() bool {
				waits, err := rig.consumers.Info(testwait.Context(t), session)
				return err == nil && waits.NumWaiting == 1
			})
			run := &relayRun{sessionID: session, resume: make(chan uint64, 1)}
			leave(t, rig, run, info.Name)
			restart := func() {
				t.Helper()
				_, pull, _ := rig.relays.restart(testwait.Context(t), run)
				if pull == nil {
					t.Fatal("the restart began no pull")
				}
				pull.Stop()
				run.lost = nil
			}
			records.reads.fail.Store(true)
			restart()
			rig.requireSameConsumer(t, session, info.Created)
			records.reads.fail.Store(false)
			restart()
			if created := rig.created(t, session); created.Equal(info.Created) {
				t.Fatal("the consumer still holds the pull request that nobody answers")
			}
		})
	}
}

func TestATopicAddedBesideACreateUnderWayGetsItsMail(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name          string
		before, after bool
	}{
		{"the records answer", false, false},
		{"the records fail after the first registration", false, true},
		{"the records fail before it", true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			const session = "ses_topic_beside_create"
			rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			rig.deps.clock, rig.deps.consumers.clock = clock.Real(), clock.Real()
			records := followMoves(t, rig.sessionConsumerRig)
			records.look(t)
			standIn := startSessionStandIn(t, rig.url, session, answerDone)
			rig.relays.setOwned(endlessTerm())
			held := holdCreates(t, rig.sessionConsumerRig, session, nil)
			landed := make(chan string, 1)
			rig.deps.consumers.afterLand = func(id string) { landed <- id }
			records.reads.fail.Store(c.before)
			rig.subscribe(t, consumerRegistration(session, "epoch-1"))
			records.reads.fail.Store(c.after)
			rig.subscribe(t, consumerRegistration(session, "epoch-1", otherTopic))
			held.let()
			testwait.Receive(t, "the create to land", landed)
			added, _ := rig.storeEvent(t, otherTopic)
			own, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(session))
			if c.after {
				waitFor(t, "a restart that finds a topic missing", func() bool {
					return len(linesIn(rig.harness.logs.String(), relayLacksATopic, map[string]any{"session_id": session})) > 0
				})
			}
			rig.subscribe(t, consumerRegistration(session, "epoch-1", otherTopic))
			for _, want := range []contracts.Envelope{added, own} {
				if frame := testwait.Receive(t, "the next message", standIn.frames); frame.item.EventID != want.EventID {
					t.Fatalf("got the message on %s, want the one on %s", frame.item.Topic, want.Topic)
				}
			}
		})
	}
}

func TestASideThatIsNotKnownRefusesOtherTopicsBesideACreateUnderWay(t *testing.T) {
	t.Parallel()
	const session = "ses_create_under_way"
	rig := newSessionConsumerRig(t)
	rig.deps.clock, rig.deps.consumers.clock = clock.Real(), clock.Real()
	records := followMoves(t, rig)
	held := holdCreates(t, rig, session, nil)
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	records.damage(t, session)
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	rig.refusedSubscribe(t, consumerRegistration(session, "epoch-1", otherTopic)).requireRefused(t, http.StatusServiceUnavailable, "path_unknown")
	held.let()
}

func TestAHeartbeatIsRefusedOnceTheSessionMoves(t *testing.T) {
	t.Parallel()
	c, s := newCauseCase(t, causeRigConfig{}), newCauseSession(t, "moves", "notifications.team.moves")
	records := followMoves(t, c.a.sessionConsumerRig)
	c.keep(t, s)
	records.put(t, s.id, moveOpen)
	c.a.deps.consumers.paths.Ask(testwait.Context(t), s.id, nil)
	c.register(t, s, "a heartbeat once the move is open", causeWant{path: causeFull, status: http.StatusServiceUnavailable, reason: "path_elsewhere"})
	if _, err := c.a.consumers.Info(testwait.Context(t), s.id); err != nil {
		t.Fatalf("the consumer of a session whose move may still be given up: %v", err)
	}
}

func TestARegistrationBesideItsOwnCreateHearsOfTheMove(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*native.Transfer){"open": moveOpen, "new_side": moveEnded(native.SideNative, false)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			session := "ses_moves_beside_create_" + name
			rig := newSessionConsumerRig(t)
			rig.deps.clock, rig.deps.consumers.clock = clock.Real(), clock.Real()
			records := followMoves(t, rig)
			held := holdCreates(t, rig, session, nil)
			defer held.let()
			rig.subscribe(t, consumerRegistration(session, "epoch-1"))
			records.put(t, session, change)
			for _, topics := range [][]string{nil, {otherTopic}} {
				rig.refusedSubscribe(t, consumerRegistration(session, "epoch-1", topics...)).requireRefused(t, http.StatusServiceUnavailable, "path_elsewhere")
			}
		})
	}
}

func TestAHeartbeatPastTheListenersTrustServesOnWhileTheSideIsNotKnown(t *testing.T) {
	t.Parallel()
	whileTheSideIsNotKnown(t, func(t *testing.T, begin func(*moveRecords, string)) {
		c, s := newCauseCase(t, causeRigConfig{}), newCauseSession(t, "trust_ends", "notifications.team.moves")
		records := followMoves(t, c.a.sessionConsumerRig)
		moment := c.trustClock()
		c.keep(t, s)
		created := c.a.created(t, s.id)
		begin(records, s.id)
		asked := records.reads.asked.Load()
		moment.Advance(registrationTrustedFor(s.id))
		for _, beat := range []string{"the first heartbeat past the trust", "the one after it"} {
			c.register(t, s, beat+", while the side is not known", wantFullPath)
		}
		if records.reads.asked.Load() == asked {
			t.Error("no heartbeat past the trust asked for the session's path")
		}
		standIn := startSessionStandIn(t, c.url, s.id, answerDone)
		event, _ := c.a.storeEvent(t, "notifications.team.moves")
		requireFrames(t, standIn.receive(t, 1), event)
		c.a.requireSameConsumer(t, s.id, created)
	})
}

func TestMailThatTheWalkPassedBeforeAReturnIsTold(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t)
	records := followMoves(t, rig.sessionConsumerRig)
	rig.elsewhere.delivery = records.delivery
	records.delivery.returned.ctx = nil
	records.leave(t, rig.relayRig, expirySession)
	start := rig.storeBeside(t)
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	records.putReturned(t, expirySession, rig.streamID(t), start, func(*native.TransferStart) {})
	if _, err := rig.relays.finishReturnOnce(testwait.Context(t), expirySession); err != nil {
		t.Fatal(err)
	}
	rig.ageOut(t, lost)
	rig.requireGaps(t, "while the session can still prove that it lost nothing", expiryReturn{}, false)
	rig.times.pass(session.ExpiryLossPatience)
	rig.setClock(rig.now())
	rig.requireGaps(t, "an hour after mail of the time on the new side has expired", expiryReturn{}, true, false)
}
