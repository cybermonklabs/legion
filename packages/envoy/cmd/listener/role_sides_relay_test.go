//go:build testhooks

package main

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	sidesWriter    = "ses_sides_writer"
	sidesNakDelay  = 50 * time.Millisecond
	relayGaveBack  = "listener session relay gave a role message back to the server"
	saysThatItMove = "is moving between the listener and the role service"
)

type sidesRelay struct {
	*sidesRig
	holder, other string
	heard         *heardFrames
	ahead         atomic.Int64
}

func (r *sidesRig) relayWith(nakDelay time.Duration) *sidesRelay {
	relay := &sidesRelay{sidesRig: r}
	r.relays.cfg.sides, r.relays.nakDelay = r.deps.sides, nakDelay
	r.relays.cfg.now = func() time.Time { return time.Now().Add(time.Duration(relay.ahead.Load())) }
	return relay
}

func startSidesRelay(t *testing.T, rest roles.Group, nakDelay time.Duration) *sidesRelay {
	t.Helper()
	relay := newSidesRig(t, onListener(sidesSmall), rest).relayWith(nakDelay)
	relay.heard = hear(t, startSessionStandIn(t, relay.url, sidesHolder, answerDone))
	relay.holder, relay.other = relay.register(t, sidesHolder, "epoch-1", "INFRA"), relay.register(t, sidesOther, "epoch-1", "INFRA")
	return relay
}

type relayedMail struct {
	event string
	seq   uint64
}

func (r *sidesRig) roleMail(t *testing.T, count int) []relayedMail {
	t.Helper()
	mail := make([]relayedMail, count)
	for i := range mail {
		item := passEnvelope(sidesRole, "agent", sidesWriter, roleForwardDedupePrefix+id.New(), "for the holder of the role")
		ack, err := r.harness.client.JS().Publish(contracts.LegacyAgentSubject(sidesHolder), marshalListenerEnvelope(t, item))
		if err != nil {
			t.Fatalf("store a role message on the session's own subject: %v", err)
		}
		mail[i] = relayedMail{item.EventID, ack.Sequence}
	}
	return mail
}

func (r *sidesRig) givenBack(t *testing.T, mail relayedMail) (times int) {
	t.Helper()
	for _, line := range passLines(t, r.harness.logs.String(), map[string]any{"session_id": sidesHolder, "event_id": mail.event}) {
		if message, _ := line["msg"].(string); strings.HasPrefix(message, relayGaveBack) {
			times++
		}
	}
	return times
}

func (r *sidesRig) copiesInLane(t *testing.T, event string) int {
	t.Helper()
	return copiesOf(storedEnvelopes(t, r.harness.client, bus.KeptRoleSubject(sidesRole)), event)
}

func (r *sidesRelay) requireNotCopied(t *testing.T, message relayedMail) {
	t.Helper()
	if copies := r.copiesInLane(t, message.event); copies != 0 {
		t.Fatalf("the relay copied the role message into the kept lane of a role, %d times", copies)
	}
}

func (r *sidesRelay) hears(t *testing.T, what string, mail ...relayedMail) {
	t.Helper()
	for _, message := range mail {
		testwait.Until(t, what, func() (string, bool) {
			r.requireNotCopied(t, message)
			return fmt.Sprintf("given back %d times", r.givenBack(t, message)), r.heard.count(message.event) > 0
		})
	}
}

func (r *sidesRelay) hearsItsOwnMail(t *testing.T) {
	t.Helper()
	direct, _ := r.storeEvent(t, contracts.LegacyAgentSubject(sidesHolder))
	r.heard.awaitEach(t, "the session to receive its direct message while a role message waits", direct.EventID)
}

func (r *sidesRelay) areGivenBackAgain(t *testing.T, mail []relayedMail) {
	t.Helper()
	before := make([]int, len(mail))
	for i, message := range mail {
		before[i] = r.givenBack(t, message)
	}
	testwait.Until(t, "the relay to give each role message back to the server twice more", func() (string, bool) {
		info, err := r.consumers.Info(testwait.Context(t), sidesHolder)
		if err != nil {
			t.Fatal(err)
		}
		now, all := make([]int, len(mail)), true
		for i, message := range mail {
			r.requireNotCopied(t, message)
			switch {
			case r.heard.count(message.event) != 0:
				t.Fatal("the relay handed the role message to a session that the serving side does not name as the holder")
			case info.AckFloor.Stream >= message.seq:
				t.Fatal("the relay acknowledged a role message that nobody has read")
			}
			now[i] = r.givenBack(t, message)
			all = all && now[i] >= before[i]+2
		}
		return fmt.Sprintf("given back %v times, before %v", now, before), all
	})
}

func (r *sidesRelay) requireWaiting(t *testing.T, when string, mail []relayedMail) {
	t.Helper()
	awaitAckState(t, r.consumers, sidesHolder, len(mail), 0)
	info, err := r.consumers.Info(testwait.Context(t), sidesHolder)
	if err != nil {
		t.Fatal(err)
	}
	if info.AckFloor.Stream >= mail[0].seq {
		t.Errorf("%s the role message at %d is acknowledged: the floor is %d", when, mail[0].seq, info.AckFloor.Stream)
	}
	for _, message := range mail {
		if copies := r.copiesInLane(t, message.event); copies != 0 {
			t.Errorf("%s the kept lane holds %d copies of the role message, want none", when, copies)
		}
		requireNoneHeard(t, r.heard, when+" the session", message.event)
	}
	if told := r.storedFor(t, sidesWriter); len(told) != 0 {
		t.Errorf("%s the sender is told %+v, want no word", when, told)
	}
}

func TestARoleMessageOnASessionsOwnSubjectReachesItOnlyWhileTheServingSideNamesItAsHolder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		from       roles.Group
		lose, back func(t *testing.T, relay *sidesRelay)
	}{
		{
			"another session takes the role at the service", onService(),
			func(t *testing.T, relay *sidesRelay) { relay.takes(t, relay.other, sidesOther, sidesRole) },
			func(t *testing.T, relay *sidesRelay) { relay.takes(t, relay.holder, sidesHolder, sidesRole) },
		},
		{
			"the session gives the role up at the service", onService(),
			func(t *testing.T, relay *sidesRelay) {
				requireStatus(t, relay.claimRole(t, relay.holder, "/v1/interests/unsubscribe", map[string]any{
					"session_id": sidesHolder, "topics": []string{contracts.RoleTopicPrefix + sidesRole}, "client_instance_id": "epoch-1",
				}), 200, "the release")
			},
			func(t *testing.T, relay *sidesRelay) { relay.takes(t, relay.holder, sidesHolder, sidesRole) },
		},
		{
			"the session holds an old claim at the listener alone", onListener(),
			func(t *testing.T, relay *sidesRelay) { relay.serveAtOnce(t, onListener(sidesSmall), onService()) },
			func(t *testing.T, relay *sidesRelay) { relay.takes(t, relay.holder, sidesHolder, sidesRole) },
		},
		{
			"the group leaves the listener", onListener(),
			func(t *testing.T, relay *sidesRelay) {
				relay.serve(t, onListener(sidesSmall), movingFrom(roles.GroupListener))
			},
			func(t *testing.T, relay *sidesRelay) { relay.serve(t, onListener(sidesSmall), onListener()) },
		},
		{
			"the group leaves the service", onService(),
			func(t *testing.T, relay *sidesRelay) {
				relay.serveAtOnce(t, onListener(sidesSmall), movingFrom(roles.GroupService))
			},
			func(t *testing.T, relay *sidesRelay) { relay.serveAtOnce(t, onListener(sidesSmall), onService()) },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			relay := startSidesRelay(t, row.from, sidesNakDelay)
			relay.takes(t, relay.holder, sidesHolder, sidesRole)
			relay.hears(t, "the holder to receive the role's message", relay.roleMail(t, 1)...)

			row.lose(t, relay)
			mail := relay.roleMail(t, 3)
			relay.hearsItsOwnMail(t)
			relay.areGivenBackAgain(t, mail)
			relay.requireWaiting(t, "once the session is not the holder", mail)

			relay.ahead.Store(int64(roleKeepWindow + time.Minute))
			relay.areGivenBackAgain(t, mail)
			relay.hearsItsOwnMail(t)
			relay.requireWaiting(t, "more than an hour later", mail)

			row.back(t, relay)
			relay.hears(t, "the session to receive the role's messages once it is the holder again", mail...)
			awaitAcked(t, relay.consumers, sidesHolder, mail[len(mail)-1].seq)
			for _, message := range mail {
				if copies := relay.copiesInLane(t, message.event); copies != 0 || relay.heard.count(message.event) != 1 {
					t.Errorf("the role message was heard %d times and has %d copies in the kept lane, want it heard once", relay.heard.count(message.event), copies)
				}
			}
			if t.Failed() {
				t.Logf("the role service: %s", relay.serviceLogs)
			}
		})
	}
}

func TestTheRelayWaitsBeforeItAsksAgainForARoleMessageThatItGaveBack(t *testing.T) {
	t.Parallel()
	relay := startSidesRelay(t, onService(), relayNakDelayMax)
	mail := relay.roleMail(t, 1)
	testwait.Eventually(t, "the relay to give the role message back", func() bool { return relay.givenBack(t, mail[0]) > 0 })
	for range 20 {
		relay.hearsItsOwnMail(t)
	}
	if times := relay.givenBack(t, mail[0]); times != 1 {
		t.Errorf("with a delay of %s the relay gave the message back %d times during twenty direct messages, want once", relayNakDelayMax, times)
	}
}

func TestAServiceThatTakesTheRelaysQuestionAndNeverAnswersHoldsUpNoOtherMail(t *testing.T) {
	t.Parallel()
	relay := startSidesRelay(t, onService(), sidesNakDelay)
	relay.takes(t, relay.holder, sidesHolder, sidesRole)
	relay.stopService(t)
	unanswered := relay.watchCalls(t)
	mail := relay.roleMail(t, 1)
	if question := testwait.Receive(t, "the relay's question who holds the role", unanswered); !strings.HasPrefix(question.Subject, native.RoleServicePrefix+native.RoleCallVerbRead+".") {
		t.Fatalf("UNKNOWN: the listener asked %s, and the test waits for the question who holds the role", question.Subject)
	}
	relay.hearsItsOwnMail(t)
	relay.requireWaiting(t, "while the service gives no answer", mail)
	relay.startService(t)
	relay.hears(t, "the holder to receive the role's message once the service answers", mail...)
}

func TestTheReadersAnswerEndsARoleMessageThatItGotBeforeItsListenerStoppedServingTheRole(t *testing.T) {
	t.Parallel()
	for _, side := range []struct {
		name string
		lose func(t *testing.T, relay *sidesRelay)
	}{
		{"service", func(t *testing.T, relay *sidesRelay) { relay.takes(t, relay.other, sidesOther, sidesRole) }},
		{"moving", func(t *testing.T, relay *sidesRelay) {
			relay.serve(t, onListener(sidesSmall), movingFrom(roles.GroupService))
		}},
	} {
		for _, refuses := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, refuses %t", side.name, refuses), func(t *testing.T) {
				t.Parallel()
				relay := newSidesRig(t, onListener(sidesSmall), onService()).relayWith(sidesNakDelay)
				handles := answerReceived
				if refuses {
					handles, relay.relays.receiptWait = nil, time.Minute
				}
				reader := startSessionStandIn(t, relay.url, sidesHolder, handles)
				relay.holder, relay.other = relay.register(t, sidesHolder, "epoch-1", "INFRA"), relay.register(t, sidesOther, "epoch-1", "INFRA")
				relay.takes(t, relay.holder, sidesHolder, sidesRole)
				mail := relay.roleMail(t, 1)
				frame := reader.receive(t, 1)[0]
				side.lose(t, relay)
				if info, err := relay.consumers.Info(testwait.Context(t), sidesHolder); err != nil || info.NumAckPending != 1 {
					t.Fatalf("UNKNOWN: before the reader's answer the consumer is %+v (%v), want the one message unanswered", info, err)
				}
				if refuses {
					reader.withhold(frame)
				} else {
					reader.reply(frame, bus.RelayReplyDone)
				}
				testwait.Eventually(t, "the reader's answer to end the role message", func() bool {
					info, err := relay.consumers.Info(testwait.Context(t), sidesHolder)
					return err == nil && info.NumAckPending == 0 && info.AckFloor.Stream >= mail[0].seq
				})
				if copies := relay.copiesInLane(t, mail[0].event); copies != 0 {
					t.Errorf("the kept lane holds %d copies of a message that its reader has answered", copies)
				}
			})
		}
	}
}

func TestAMessageThatAProgramPublishesOnARolesOwnTopicReachesTheSideThatServesTheRole(t *testing.T) {
	t.Parallel()
	const beforeForward, betweenTries = "right before the forward", "between two tries of the forward"
	for _, row := range []struct {
		name  string
		group roles.Group
		moves string
	}{
		{"listener", onListener(), ""},
		{"service", onService(), ""},
		{"moving", movingFrom(roles.GroupListener), ""},
		{"moves " + beforeForward, onListener(), beforeForward},
		{"moves " + betweenTries, onListener(), betweenTries},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener(sidesSmall), onListener())
			rig.takes(t, rig.register(t, sidesHolder, "epoch-1", "INFRA"), sidesHolder, sidesRole)
			side := row.group.Side
			switch side {
			case roles.GroupService:
				rig.movesToTheService(t, true)
			case roles.GroupMoving:
				rig.readsTheMove(t)
			}
			delivery := rig.harness.config
			delivery.sides, delivery.roleLaneElsewhere = rig.deps.sides, rig.deps.delivery.roleLaneElsewhere
			delivery.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
				switch row.moves {
				case beforeForward:
					rig.movesToTheService(t, true)
				case betweenTries:
					return func() (bus.StoredAck, error) {
						rig.movesToTheService(t, true)
						return bus.StoredAck{}, rig.deps.sides.serves(sidesRole)
					}, nil
				}
				return rig.deps.delivery.forwardRole(ctx, subject, item, msgID, timeout, keep)
			}
			if row.moves != "" {
				side = roles.GroupService
			}
			lane := wireTestRoleForwarder(t, delivery)
			conn := rig.harness.client.Connection()
			if _, err := conn.Subscribe(contracts.RoleTopicPrefix+">", coreTestHandler(t, lane)); err != nil {
				t.Fatal(err)
			}
			if err := conn.Flush(); err != nil {
				t.Fatal(err)
			}
			item := passEnvelope(sidesRole, "agent", sidesOther, "past-every-route", "past every route")
			if err := rig.admin.Publish(contracts.RoleTopicPrefix+sidesRole, marshalListenerEnvelope(t, item)); err != nil {
				t.Fatal(err)
			}
			places := func() (kept, handed, atService int) {
				for _, stored := range rig.storedFor(t, sidesHolder) {
					if stored.EventID == item.EventID {
						handed++
					}
				}
				return rig.copiesInLane(t, item.EventID), handed, rig.mailOf(t, sidesRole)
			}
			const notTaken = "listener could not hand a message that a program published on a role's subject"
			testwait.Eventually(t, "the message to reach a side, or to count as not delivered", func() bool {
				kept, handed, atService := places()
				return kept+handed+atService > 0 || strings.Contains(rig.harness.logs.String(), notTaken)
			})
			lane.roleForwards.settled(t)
			sweepOnce(testwait.Context(t), *rig.deps.delivery)
			want := map[roles.GroupSide][3]int{roles.GroupListener: {0, 1, 0}, roles.GroupService: {0, 0, 1}, roles.GroupMoving: {}}[side]
			if kept, handed, atService := places(); [3]int{kept, handed, atService} != want {
				t.Errorf("the message has %d copies in the kept lane, %d with the holder of the listener's claim and %d at the service, want %v", kept, handed, atService, want)
			}
			if counted := strings.Contains(rig.metrics(), fmt.Sprintf("test_role_lane_elsewhere_total{side=%q} 1\n", side)); counted == (side == roles.GroupListener) {
				t.Errorf("the metrics count the message for the side %s: %t", side, counted)
			}
			failed := passLines(t, rig.harness.logs.String(), map[string]any{"level": "ERROR", "event_id": item.EventID})
			if told := len(failed) == 1; len(failed) > 1 || told != (side == roles.GroupMoving) {
				t.Errorf("the listener logs %v as errors, want one line for a message that no side took and none for another", failed)
			}
		})
	}
}

func (r *sidesRig) readsTheMove(t *testing.T) {
	t.Helper()
	rolestoretest.Serve(t, r.admin, onListener(sidesSmall), movingFrom(roles.GroupListener))
	for _, key := range roleKeys {
		if err := r.deps.sides.look(testwait.Context(t), key); err != nil {
			t.Errorf("UNKNOWN: the listener did not read %s: %v", key, err)
		}
	}
	if side := r.deps.sides.of(sidesRole); side.side != roles.GroupMoving || side.away != roleMoves {
		t.Errorf("UNKNOWN: the listener reads %+v, and the test needs a move", side)
	}
}

func TestAnActThatIsHeldBetweenItsLookAndItsWriteWritesNothingOnceTheListenerHasReadTheMove(t *testing.T) {
	t.Parallel()
	claims := func(t *testing.T, rig *sidesRig, token, _ string) {
		requireTryAgain(t, rig.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole, "soft": true}),
			"the held claim", listenerwire.CodeRoleClaimNotWritten, "", saysThatItMove)
	}
	for _, row := range []struct {
		name         string
		looks        int32
		holds, keeps bool
		act          func(t *testing.T, rig *sidesRig, token, sender string)
	}{
		{"a claim after its first look", 1, false, false, claims},
		{"a claim right before its write", 2, false, false, claims},
		{"a send", 1, true, false, func(t *testing.T, rig *sidesRig, _, sender string) {
			requireTryAgain(t, rig.publish(t, sender, sidesOther, sidesRole, "held-send"), "the held send", listenerwire.CodeNotSent, notSentPrefix, saysThatItMove)
		}},
		{"a sweep", 2, true, true, func(t *testing.T, rig *sidesRig, _, _ string) {
			sweepOnce(testwait.Context(t), *rig.deps.delivery)
			rig.awaitHandoverIdle(t, sidesRole)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener(sidesSmall), onListener())
			token, sender := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
			if row.holds {
				rig.takes(t, token, sidesHolder, sidesRole)
			}
			rig.awaitHandoverIdle(t, sidesRole)
			if row.keeps {
				rig.keepAtListener(t, "held-sweep")
			}
			claimed := rig.claimAtListener(t, sidesRole)
			rig.afterGuards(t, row.looks, func() { rig.readsTheMove(t) })
			row.act(t, rig, token, sender)
			if after := rig.claimAtListener(t, sidesRole); after.Revision != claimed.Revision {
				t.Errorf("%s that was held during the move wrote the claim %+v", row.name, after)
			}
			if stored := rig.storedFor(t, sidesHolder); len(stored) != 0 {
				t.Errorf("%s that was held during the move handed over %+v", row.name, stored)
			}
		})
	}
}
