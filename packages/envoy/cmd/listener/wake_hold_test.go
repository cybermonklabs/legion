package main

import (
	"context"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A listener that stops while it holds the stream's last delivery makes one more attempt. The broker
// must hear progress through that attempt, which can read many followed sessions, and shutdown must
// wait for it before it stops the client the attempt publishes through.
func TestAHeldWakesLastAttemptAnswersProgressAndShutdownWaitsForIt(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	answers, err := conn.SubscribeSync("held.progress")
	if err != nil {
		t.Fatal(err)
	}
	bound, err := conn.SubscribeSync("held.source")
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	lifetime, stop := context.WithCancel(t.Context())
	t.Cleanup(stop)
	holds := newWakeHolds(lifetime)
	holds.beatEvery = 20 * time.Millisecond
	inAttempt, release := make(chan struct{}), make(chan struct{})
	cfg := listenerDeliveryHandlerConfig{
		logger:    logging.New("test"),
		wakeHolds: holds,
		redeliver: func(deliveryMessage) {
			close(inAttempt)
			<-release
		},
	}
	message := deliveryMessage{
		msg:      &natsgo.Msg{Subject: "held.source", Reply: "held.progress", Sub: bound},
		metadata: &natsgo.MsgMetadata{NumDelivered: consumerMaxDeliver, Timestamp: time.Now()},
	}
	holds.hold(cfg, message, contracts.Envelope{Topic: "held.source"}, "ses_held_progress")
	stop()
	testwait.Receive(t, "the attempt after the hold's wait", inAttempt)
	for {
		if _, err := answers.NextMsg(10 * time.Millisecond); err != nil {
			break
		}
	}
	if _, err := answers.NextMsg(2 * time.Second); err != nil {
		t.Errorf("no progress answer while the attempt after the hold's wait ran (%v): the broker can spend the delivery the listener still works on", err)
	}
	short, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if holds.wait(short) {
		t.Error("shutdown went on while the held wake's last attempt still ran")
	}
	close(release)
	if !holds.wait(testwait.Context(t)) {
		t.Error("the held wake's last attempt never ended")
	}
}
