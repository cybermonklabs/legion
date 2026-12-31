//go:build testhooks

package main

import (
	"context"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAStopHandsBackAnUndecidedMessagePastItsTwentiethDelivery(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	acks := watchAcks(t, uri)
	pod := newUndecidedPod(t, uri, "pod-a")
	pod.read(t, "session")
	pod.ahead.Store(int64(2 * undecidedDelayMax))
	inHand := make(chan struct{})
	decide := pod.handler
	pod.handler = func(ctx context.Context, msg *natsgo.Msg) {
		meta, err := msg.Metadata()
		if err != nil {
			t.Errorf("read the delivery's metadata: %v", err)
			return
		}
		if meta.NumDelivered <= consumerMaxDeliver {
			if err := msg.Nak(); err != nil {
				t.Errorf("send delivery %d back: %v", meta.NumDelivered, err)
			}
			return
		}
		close(inHand)
		<-ctx.Done()
		decide(ctx, msg)
	}
	pod.start(t)
	handle, received := recordingHandler()
	next := startReceiverRig(t, uri, undecidedMachine, "pod-b", handle, testReceiveTiming(), patientLeaseTiming())
	waitFor(t, "the next pod to read the lease", func() bool { return next.lease.Status().ActiveInstance == "pod-a" })

	sequence := pod.publish(t, followedTeamTopic, "past-20-at-the-stop")
	testwait.Receive(t, "the pod to have the message's 21st delivery in hand", inHand)
	stopReceiver(pod.receiverRig)
	if answer := acks.answer(t, pod.consumer, sequence, consumerMaxDeliver+1); !answer.waited(handBackDelay) {
		t.Fatalf("the stopping pod answered %s, want the message handed back for %s", answer, handBackDelay)
	}
	if message := awaitReceived(t, received, 2*consumerAckWait, "the next pod"); message.delivered < consumerMaxDeliver+2 {
		t.Fatalf("the next pod received delivery %d, want delivery %d or later", message.delivered, consumerMaxDeliver+2)
	}
}
