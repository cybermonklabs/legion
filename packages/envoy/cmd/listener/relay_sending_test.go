//go:build testhooks

package main

import (
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func doneWord(frame relayedFrame) *natsgo.Msg {
	done := natsgo.NewMsg(frame.msg.Reply)
	done.Data = []byte(bus.RelayReplyDone)
	return done
}

func socketWord(t *testing.T, rig *relayRig, sessionID string, frame *natsgo.Msg) *natsgo.Msg {
	t.Helper()
	answers := make(chan *natsgo.Msg, 1)
	watcher := testnats.Connect(t, rig.url)
	if _, err := watcher.ChanSubscribe(frame.Reply, answers); err != nil {
		t.Fatalf("subscribe the frame's reply subject: %v", err)
	}
	if err := watcher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	socketOver(t, rig, sessionID, nil).withhold(frame, frame.Header.Get(bus.RelayHeaderSubject), frameDrops(withheldProjectNotHeld), nil)
	return testwait.Receive(t, "the socket's answer to the withheld frame", answers)
}

func TestTheSocketNamesTheSendingThatItWithholds(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_sending"
	rig := expiryRelay(t)
	for _, row := range []struct{ name, sending, want string }{
		{"a first sending, whose frame names none", "", "1"},
		{"a repeat", "2", "2"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			frame := natsgo.NewMsg(bus.DeliverSubject(sessionID))
			frame.Reply = relayFrameReceipt(sessionID)
			frame.Header = bus.RelayFrameHeader(contracts.LegacyAgentSubject(sessionID), 7, "stream", 1, time.Now(), false, bus.RelayGapRetention)
			if row.sending != "" {
				frame.Header.Set(relayHeaderSending, row.sending)
			}
			want := withheldWord(relayedFrame{msg: frame})
			want.Header.Set(relayHeaderSending, row.want)
			if answer := socketWord(t, rig, sessionID, frame); string(answer.Data) != string(want.Data) || !reflect.DeepEqual(answer.Header, want.Header) {
				t.Errorf("the socket answered %q with the headers %v, want %q with %v", answer.Data, answer.Header, want.Data, want.Header)
			}
		})
	}
}

func shownAgainAfterAPause(t *testing.T) (rig *expiryRig, met *metrics.Registry, standIn *sessionStandIn, first, second relayedFrame) {
	t.Helper()
	rig = expiryRigOn(t, edgeExpiryRelay(t))
	rig.join(t, expirySession)
	met = countOutcomes(rig.relayRig)
	mail := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "after the walk", mail)
	rig.storeBeside(t)
	fake := clocktest.New(rig.now())
	rig.relays.clock = fake
	standIn = rig.attach(t, nil)
	first = standIn.receive(t, 1)[0]
	rig.awaitStartJudged(t)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, rig.sessionID)
	fake.Set(expireReceiptWaitIntoPause(t, fake, relayPauseFirst))
	second = standIn.receive(t, 1)[0]
	if first.seq != mail || second.seq != mail || first.msg.Reply != second.msg.Reply {
		t.Fatalf("UNKNOWN: the session was sent the messages at %d and %d for the replies %s and %s, want the one at %d twice for one reply", first.seq, second.seq, first.msg.Reply, second.msg.Reply, mail)
	}
	return rig, met, standIn, first, second
}

func TestAnAnswerToAFrameThatWasSentAgainAfterAPause(t *testing.T) {
	t.Parallel()
	socket := func(t *testing.T, rig *expiryRig, frame relayedFrame) *natsgo.Msg {
		t.Helper()
		return socketWord(t, rig.relayRig, rig.sessionID, frame.msg)
	}
	for _, row := range []struct {
		name          string
		words         func(t *testing.T, rig *expiryRig, first, second relayedFrame) []*natsgo.Msg
		told          bool
		refused, done float64
	}{
		{"the socket withheld the first sending", func(t *testing.T, rig *expiryRig, first, _ relayedFrame) []*natsgo.Msg {
			t.Helper()
			return []*natsgo.Msg{socket(t, rig, first)}
		}, true, 1, 0},
		{"the socket withheld the first sending and the session answered the repeat", func(t *testing.T, rig *expiryRig, first, second relayedFrame) []*natsgo.Msg {
			t.Helper()
			return []*natsgo.Msg{socket(t, rig, first), doneWord(second)}
		}, false, 1, 1},
		{"the socket withheld the repeat", func(t *testing.T, rig *expiryRig, _, second relayedFrame) []*natsgo.Msg {
			t.Helper()
			return []*natsgo.Msg{socket(t, rig, second)}
		}, false, 1, 0},
		{"a socket of an older build withheld the first sending", func(_ *testing.T, _ *expiryRig, first, _ relayedFrame) []*natsgo.Msg {
			return []*natsgo.Msg{withheldWord(first)}
		}, false, 1, 0},
		{"the session answered the first sending", func(_ *testing.T, _ *expiryRig, first, _ relayedFrame) []*natsgo.Msg {
			return []*natsgo.Msg{doneWord(first)}
		}, false, 0, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, met, standIn, first, second := shownAgainAfterAPause(t)
			for _, word := range row.words(t, rig, first, second) {
				rig.takeWord(t, word)
			}
			requireCounts(t, met, outcomeCounts{outcomeSeries(outcomeRefused): row.refused, outcomeSeries(outcomeDone): row.done})
			back := expiryReturn{}
			if row.told {
				rig.ageOut(t, first.seq)
				told := rig.requireLoss(t, "after the repeat expired with no answer", back, first.seq)
				rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
				rig.requireNoLoss(t, "at the next registration", back)
				return
			}
			after := rig.store(t, rig.inbox())
			next := standIn.receive(t, 1)
			requireSequences(t, next, after)
			standIn.reply(next[0], bus.RelayReplyDone)
			awaitAcked(t, rig.consumers, rig.sessionID, after)
			rig.ageOut(t, first.seq)
			rig.requireNoLoss(t, "after the answered message left the stream", back)
		})
	}
}
