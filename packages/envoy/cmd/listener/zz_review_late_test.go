//go:build testhooks

package main

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestZZReviewALateWithholdingBeforeTheMessageExpires(t *testing.T) {
	t.Parallel()
	for name, late := range map[string]bool{"control: no late word": false, "the first socket's word comes late": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newExpiryRig(t)
			seq := r.storeProjectMail(t, "PRIV")
			r.pass(t, walkedAge)
			r.requireOwed(t, "before the first delivery", seq)
			r.setClock(time.Now().Add(agedMailLife - time.Minute))
			r.storeBeside(t)
			r.relays.receiptWait = time.Minute
			s := r.attach(t, nil)
			first := s.receive(t, 1)[0]
			r.awaitStartJudged(t)
			awaitSessionConsumerStored(t, r.harness.client.Conn, r.sessionID)
			r.comeBack(t, expiryReturn{epoch: "epoch-2"})
			second := s.receive(t, 1)[0]
			if first.seq != seq || second.seq != seq || first.msg.Reply == second.msg.Reply {
				t.Fatal("expected two different deliveries of the same message")
			}
			s.reply(second, bus.RelayReplyReceived)
			r.awaitStartJudged(t)
			if late {
				word := natsgo.NewMsg(first.msg.Reply)
				word.Data = []byte(bus.RelayReplyDone)
				word.Header.Set(relayHeaderAnswer, relayAnswerWithheld)
				word.Header.Set(relayHeaderAnswerReason, withheldProjectNotHeld)
				word.Header.Set(relayHeaderWithheld, "true")
				r.relays.onReply(word)
				if !r.relays.lines.wait(testwait.Context(t)) {
					t.Fatal("the late reply did not finish")
				}
			}
			r.ageOut(t, seq)
			r.setClock(time.Now().Add(agedMailLife + time.Minute))
			if err := r.relays.judgeExpiry(testwait.Context(t), r.sessionID); err != nil {
				t.Fatal(err)
			}
			r.requireLoss(t, "after the second delivery expired unanswered", expiryReturn{epoch: "epoch-2"}, seq)
		})
	}
}
