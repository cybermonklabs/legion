package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAMessageWithItsOwnKeepTimeThatNATSCannotReadHoldsUpNoEvent(t *testing.T) {
	t.Parallel()
	const keepFor = 3 * time.Hour
	lane := keptLane{role: passRole, keepFor: keepFor}
	for _, row := range []struct {
		name   string
		cursor bool
		damage func(reads *bustest.UnreadableReads, kept uint64)
	}{
		{"the lane's last message", false, func(reads *bustest.UnreadableReads, kept uint64) {
			reads.Fail(bustest.LastRead, lane.subject(), -1)
			reads.Damage(lane.subject(), kept)
		}},
		{"the lane's next message", false, func(reads *bustest.UnreadableReads, kept uint64) { reads.Damage(lane.subject(), kept) }},
		{"the lane's cursor", true, func(reads *bustest.UnreadableReads, _ uint64) {
			reads.Fail(bustest.LastRead, lane.cursorSubject(), -1)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reads := bustest.StartUnreadableReads(t, testnats.URL(t))
			rig := newPassRigWith(t, rolePassMaxInFlight, privateRigOptions{url: reads.URL()})
			rig.claimed(t, passHolder, passRole, "INFRA")
			rig.goesSilent()
			delivery := *rig.deps.delivery
			delivery.clock = clocktest.TimeoutsAtGiveUp(t, clock.Real())
			rig.deps.delivery = &delivery
			damaged := passEnvelope(passRole, "agent", passSender, "damaged-"+id.New(), "a message with a keep time of its own")
			kept, err := keepRoleMessage(delivery, passRole, damaged, bus.Keep{For: keepFor, Key: damaged.DedupeKey})
			if err != nil {
				t.Fatalf("keep the message for %s: %v", keepFor, err)
			}
			awaitKeptHandoversIdle(t, &delivery, passRole)
			if row.cursor {
				if _, err := rig.harness.client.PublishCursorAt(testwait.Context(t), lane.cursorSubject(), []byte("{}"), 0); err != nil {
					t.Fatalf("write the lane's cursor: %v", err)
				}
			}
			row.damage(reads, kept.sequence)

			first, second := passEvent(passRole), passEvent(passRole)
			rig.send(t, passOf(t, passDispatch(), first)).require(t, "the event for a silent holder", http.StatusAccepted)
			rig.holdSendClock()
			rig.comesBack(t)
			rig.send(t, passOf(t, passDispatch(), second)).require(t, "the event for a holder that is back", http.StatusOK)
			requireInOrder(t, "the holder", rig.forwards(t, passHolder), first, second)

			reads.Heal()
			testwait.Eventually(t, "the message to reach the holder once NATS reads it again", func() bool {
				return len(rig.forwards(t, passHolder)) > 2
			})
			awaitKeptHandoversIdle(t, &delivery, passRole)
			requireInOrder(t, "the holder", rig.forwards(t, passHolder), first, second, damaged)
		})
	}
}

func TestAKeptEventThatMayBeStoredAlreadyIsAnsweredMaybeStoredWhereNATSCannotReadIt(t *testing.T) {
	t.Parallel()
	losesTheForwardAndThen := func(unreadable string) func(*testing.T, *passRig, *bustest.UnreadableReads) {
		return func(_ *testing.T, rig *passRig, reads *bustest.UnreadableReads) {
			var lost atomic.Bool
			delivery := *rig.deps.delivery
			forward := delivery.forwardRole
			delivery.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
				wait, err := forward(ctx, subject, item, msgID, timeout, keep)
				if err != nil || lost.Swap(true) {
					return wait, err
				}
				return func() (bus.StoredAck, error) {
					if _, err := wait(); err != nil {
						return bus.StoredAck{}, err
					}
					newest, err := delivery.client.LastStoredMessage(ctx, unreadable)
					if err != nil {
						return bus.StoredAck{}, err
					}
					reads.Fail(bustest.LastRead, unreadable, -1)
					reads.Damage(unreadable, newest.Sequence)
					return bus.StoredAck{}, errPassAckLost
				}, nil
			}
			rig.deps.delivery = &delivery
		}
	}
	for _, row := range []struct {
		name   string
		damage func(t *testing.T, rig *passRig, reads *bustest.UnreadableReads)
	}{
		{"the forward that NATS names as stored cannot be read", func(t *testing.T, rig *passRig, reads *bustest.UnreadableReads) {
			agent := contracts.LegacyAgentSubject(passHolder)
			reads.Damage(agent, rig.stored(t, agent)[0].Sequence)
		}},
		{"the forward's answer is lost, and then the lane cannot be read", losesTheForwardAndThen(bus.KeptRoleSubject(passRole))},
		{"the forward's answer is lost, and then the lane's cursor cannot be read", losesTheForwardAndThen(bus.KeptRoleCursorSubject(passRole))},
		{"another hand-over forwarded it with no answer, and the lane cannot be read", func(_ *testing.T, rig *passRig, reads *bustest.UnreadableReads) {
			delivery := *rig.deps.delivery
			keepCopy := delivery.keepPublish
			delivery.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
				reads.Fail(bustest.LastRead, subject, -1)
				ack, err := keepCopy(ctx, subject, item, msgID, keep)
				if err != nil {
					return ack, err
				}
				reads.Damage(subject, ack.Sequence)
				cursor, err := json.Marshal(bus.KeptRoleCursor{ForwardUnconfirmed: ack.Sequence})
				if err != nil {
					return ack, err
				}
				_, err = delivery.client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(passRole), cursor, 0)
				return ack, err
			}
			rig.deps.delivery = &delivery
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reads := bustest.StartUnreadableReads(t, testnats.URL(t))
			rig := newPassRigWith(t, rolePassMaxInFlight, privateRigOptions{url: reads.URL()})
			item := passEvent(passRole)
			item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
			everything := rig.holderReads(t)
			rig.claimed(t, passHolder, passRole, "INFRA")
			rig.send(t, passOf(t, passDispatch(), item)).require(t, "the event, for a live holder", http.StatusOK)
			everything()
			rig.released(t, passHolder, passRole)
			rig.forgetsItsForwards(t)
			readable := rig.deps.delivery
			row.damage(t, rig, reads)
			claim := rig.claimedBeforeTheKeep(t, func() { awaitKeptHandoversIdle(t, rig.deps.delivery, passRole) })
			answered := rig.start(t, passOf(t, passDispatch(), item))
			claim()
			if answer := receivePassed(t, "the event again", answered).require(t, "the event again", http.StatusServiceUnavailable); answer.refusal.Code != listenerwire.CodeMaybeStored {
				t.Fatalf("the event was answered %s, want the code %s", answer.body, listenerwire.CodeMaybeStored)
			}
			requireRefusedRead(t, reads)
			rig.deps.delivery = readable
			reads.Heal()
			rig.awaitLaneDrained(t)
			rig.send(t, passOf(t, passDispatch(), item)).requireOwnRepeat(t, "the event once more", item.EventID)
			rig.one(t, contracts.LegacyAgentSubject(passHolder))
		})
	}
}

func TestAKeptRoutineEventThatMayBeStoredAlreadyIsParkedAndReachesItsHolderOnce(t *testing.T) {
	t.Parallel()
	losesTheForwardAndThen := func(unreadable string) func(*testing.T, *passRig, *bustest.UnreadableReads) {
		return func(_ *testing.T, rig *passRig, reads *bustest.UnreadableReads) {
			var lost atomic.Bool
			delivery := *rig.deps.delivery
			publish := delivery.publishAutomaticEnvelope
			delivery.publishAutomatic = func(ctx context.Context, session, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
				ack, err := publish(ctx, session, subject, item, msgID, keep)
				if err != nil || lost.Swap(true) {
					return ack, err
				}
				reads.Fail(bustest.LastRead, unreadable, -1)
				return bus.StoredAck{}, errPassAckLost
			}
			rig.deps.delivery = &delivery
		}
	}
	for _, row := range []struct {
		name        string
		damage      func(t *testing.T, rig *passRig, reads *bustest.UnreadableReads)
		parksUnread bool
	}{
		{"the forward that NATS names as stored cannot be read", func(t *testing.T, rig *passRig, reads *bustest.UnreadableReads) {
			agent := contracts.LegacyAgentSubject(passHolder)
			reads.Damage(agent, rig.stored(t, agent)[0].Sequence)
		}, false},
		{"the forward's answer is lost, and then the lane cannot be read", losesTheForwardAndThen(bus.KeptRoleSubject(passRole)), false},
		{"the forward's answer is lost, and then the lane's cursor cannot be read", losesTheForwardAndThen(bus.KeptRoleCursorSubject(passRole)), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reads := bustest.StartUnreadableReads(t, testnats.URL(t))
			rig := newPassRigWith(t, rolePassMaxInFlight, privateRigOptions{url: reads.URL()})
			item := passEvent(passRole)
			everything := rig.holderReads(t)
			rig.claimed(t, passHolder, passRole, "INFRA")
			rig.send(t, passOf(t, passDispatch(), item)).require(t, "the event, for a live holder", http.StatusOK)
			everything()
			rig.released(t, passHolder, passRole)
			rig.forgetsItsForwards(t)
			readable := rig.deps.delivery
			row.damage(t, rig, reads)
			claim := rig.claimedBeforeTheKeep(t, func() { awaitKeptHandoversIdle(t, rig.deps.delivery, passRole) })
			answered := rig.start(t, passOf(t, passDispatch(), item))
			claim()
			receivePassed(t, "the event again", answered).require(t, "the event again", http.StatusAccepted)
			if row.parksUnread {
				rig.requireParkedUnread(t, reads, item.EventID)
			} else {
				requireRefusedRead(t, reads)
			}
			rig.deps.delivery = readable
			reads.Heal()
			sweepKeptRoleLanes(testwait.Context(t), *readable, newKeptRoleSweep())
			awaitKeptHandoversIdle(t, readable, passRole)
			rig.awaitLaneDrained(t)
			rig.awaitParkedLaneDrained(t)
			rig.send(t, passOf(t, passDispatch(), item)).requireOwnRepeat(t, "the event once more", item.EventID)
			rig.one(t, contracts.LegacyAgentSubject(passHolder))
		})
	}
}

func (r *passRig) awaitParkedLaneDrained(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the role's lane of parked routine copies to be drained", func() bool {
		head, err := readKeptLaneHead(testwait.Context(t), r.harness.client, keptLane{role: passRole, ordinaryOnly: true})
		return err == nil && head.last != 0 && !head.left
	})
	awaitKeptHandoversIdle(t, r.deps.delivery, passRole)
}

func (r *passRig) requireParkedUnread(t *testing.T, reads *bustest.UnreadableReads, eventID string) {
	t.Helper()
	if sent := reads.Reads(); slices.ContainsFunc(sent, func(read bustest.StoredRead) bool { return read.Unread }) {
		t.Fatalf("a damaged read was tried, want the routine copy parked before any: %+v", sent)
	}
	var parked []string
	for _, copy := range r.copies(t, bus.KeptRoleOrdinarySubject(passRole)) {
		parked = append(parked, copy.EventID)
	}
	if !slices.Equal(parked, []string{eventID}) {
		t.Fatalf("the role's lane of parked routine copies holds the events %q, want %s once", parked, eventID)
	}
}

func TestALaneThatADrainCannotReadWhileTheRetryWalksIsReadAgain(t *testing.T) {
	t.Parallel()
	d := newUnreadableDrain(t, "unread-again")
	clk := clocktest.New(time.Now())
	walking, walk := make(chan struct{}), make(chan struct{})
	cfg := d.cfg
	cfg.clock = clocktest.TimeoutsAtGiveUp(t, clk)
	cfg.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
		close(walking)
		<-walk
		return nil
	})
	unread := &keptRoleDrainError{lanes: []keptLaneFailure{{err: errors.New("this lane cannot be read"), unread: true}}}
	endKeptRoleDrain(cfg, d.role, unread)
	pause := func(what string) {
		t.Helper()
		clk.AwaitArmedAt(t, what, clk.Now().Add(roleKeepDrainRetryPause))
	}
	pause("the retry's pause")
	clk.Advance(roleKeepDrainRetryPause)
	testwait.Receive(t, "the retry's walk to forward the kept copy", walking)
	endKeptRoleDrain(cfg, d.role, unread)
	close(walk)
	pause("a retry of the lane that the second drain could not read")
	clk.Advance(roleKeepDrainRetryPause)
	awaitKeptHandoversIdle(t, &cfg, d.role)
}

func TestALaneThatTheSweepCannotReadIsReadAgainHoweverFarItsCopiesLie(t *testing.T) {
	t.Parallel()
	d := newUnreadableDrain(t, "unread-far")
	later := listenerTestEnvelope(contracts.RoleTopicPrefix+d.role, "unread-far-later."+id.New())
	if _, err := keepRoleMessage(d.cfg, d.role, later, bus.Keep{}); err != nil {
		t.Fatalf("keep a second copy on role %s's lane: %v", d.role, err)
	}
	clk := clocktest.New(time.Now())
	cfg := d.cfg
	cfg.clock, cfg.keptSearchMax, cfg.sweeping = clocktest.TimeoutsAtGiveUp(t, clk), 1, true
	startWalksThatOnlyClaimsWake(t, cfg)

	endKeptRoleDrain(cfg, d.role, &keptRoleDrainError{lanes: []keptLaneFailure{{err: errors.New("this lane cannot be read"), unread: true}}})
	clk.AwaitArmedAt(t, "the retry's pause", clk.Now().Add(roleKeepDrainRetryPause))
	clk.Advance(roleKeepDrainRetryPause)
	awaitKeptHandoversIdle(t, &cfg, d.role)

	if len(d.forwards) != 2 {
		t.Fatalf("the retry forwarded %d copies, want both", len(d.forwards))
	}
	if first, second := <-d.forwards, <-d.forwards; first != d.item.EventID || second != later.EventID {
		t.Fatalf("the retry forwarded %s and then %s, want %s and then %s", first, second, d.item.EventID, later.EventID)
	}
}
