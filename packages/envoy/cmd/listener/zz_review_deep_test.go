//go:build testhooks

package main

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestZZReviewLateWithholdingOfAnEarlierDelivery(t *testing.T) {
	t.Parallel()
	probe := &bucketWriteProbe{}
	r := expiryRigOn(t, expiryRelay(t),
		session.WithKnownSessionBucketWrap(probe.wrap))
	r.join(t, expirySession)
	seq := r.storeProjectMail(t, "PRIV")
	r.pass(t, walkedAge)
	r.requireOwed(t, "before the first delivery", seq)
	r.setClock(r.storedAt(t, seq).Add(agedMailLife - time.Second))
	r.storeBeside(t)

	r.relays.receiptWait = time.Minute
	s := r.attach(t, nil)
	first := s.receive(t, 1)[0]
	r.awaitStartJudged(t)
	awaitSessionConsumerStored(t, r.harness.client.Conn, r.sessionID)
	r.comeBack(t, expiryReturn{epoch: "epoch-2"})
	second := s.receive(t, 1)[0]
	if first.seq != seq || second.seq != seq ||
		first.msg.Reply == second.msg.Reply {
		t.Fatal("expected two different deliveries of the same message")
	}
	s.reply(second, bus.RelayReplyReceived)
	r.awaitStartJudged(t)
	r.ageOut(t, seq)

	ctx := testwait.Context(t)
	look, err := r.relays.lookAtOneExpiry(ctx, r.sessionID)
	if err != nil {
		t.Fatal(err)
	}
	read := r.relays.expiryReadOf(r.sessionID, look)
	if len(read.Unanswered) != 1 ||
		read.Unanswered[0].Sequence != seq || read.First <= seq {
		t.Fatalf("expected one expired unanswered message: %+v", read)
	}

	probe.set(func() {
		probe.beforeSend = func(_, key string) error {
			if key == r.sessionID {
				return errAnswerNotStored
			}
			return nil
		}
	})
	late := natsgo.NewMsg(first.msg.Reply)
	late.Data = []byte(bus.RelayReplyDone)
	late.Header.Set(relayHeaderAnswer, relayAnswerWithheld)
	late.Header.Set(relayHeaderAnswerReason, withheldProjectNotHeld)
	late.Header.Set(relayHeaderWithheld, "true")
	r.relays.onReply(late)
	if !r.relays.lines.wait(ctx) {
		t.Fatal("the late reply did not finish")
	}
	probe.set(func() { probe.beforeSend = nil })
	r.requireOwed(t, "before writing the judgement", seq)
	writeLateJudgement(t, r, read)
	r.requireLoss(t, "after the second delivery expired unanswered",
		expiryReturn{epoch: "epoch-2"}, seq)
}

func TestZZReviewSavedWithholdingSurvivesAnOlderJudgement(t *testing.T) {
	t.Parallel()
	r := newExpiryRig(t)
	seq := r.storeProjectMail(t, "PRIV")
	r.pass(t, walkedAge)
	r.requireOwed(t, "before delivery", seq)
	r.setClock(r.storedAt(t, seq).Add(agedMailLife - time.Second))
	r.storeBeside(t)

	disconnected := make(chan struct{}, 1)
	resume := make(chan struct{})
	defer close(resume)
	r.relays.beforeReconnectWait = func(id string) {
		if id == r.sessionID {
			select {
			case disconnected <- struct{}{}:
			default:
			}
			<-resume
		}
	}
	r.relays.receiptWait = time.Minute
	s := r.attach(t, nil)
	frame := s.receive(t, 1)[0]
	r.awaitStartJudged(t)

	look, err := r.relays.lookAtOneExpiry(testwait.Context(t), r.sessionID)
	if err != nil {
		t.Fatal(err)
	}
	read := r.relays.expiryReadOf(r.sessionID, look)
	if len(read.Unanswered) != 1 ||
		read.Unanswered[0].Sequence != seq || read.First > seq {
		t.Fatalf("expected one stored unanswered message: %+v", read)
	}

	s.withhold(frame)
	awaitAcked(t, r.consumers, r.sessionID, seq)
	r.awaitAnswersJudged(t)
	r.requireOwed(t, "after the successful withholding write")

	if err := r.deps.consumers.consumers.ForceReconnect(); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the pull to end before its restart", disconnected)
	writeLateJudgement(t, r, read)
	if record := r.readExpiry(t, r.sessionID); len(record.Owed) != 0 {
		t.Errorf("the older judgement restored the settled debt: %v",
			expirySequences(record.Owed))
	}
	r.ageOut(t, seq)
	r.requireNoLoss(t, "after a successfully recorded withholding",
		expiryReturn{})
}
