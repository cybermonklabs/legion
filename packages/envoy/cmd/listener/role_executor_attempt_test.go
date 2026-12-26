package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestExecutorUnavailableAttemptDoesNotHoldLegacyServing(t *testing.T) {
	ctx := testwait.Context(t)
	_, uri := testnats.Start(t)
	hold := testnats.StartReplyHold(t, uri)
	defer hold.Restore()
	observer := testnats.Connect(t, uri)
	defer observer.Close()
	messages, err := observer.SubscribeSync("notifications.team.executor-unavailable")
	if err != nil {
		t.Fatal(err)
	}
	defer messages.Unsubscribe()
	if err := observer.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	client := setupPublishTestClientOn(t, hold.URL())
	hold.Cut()
	retryClock := clocktest.New(time.Now())
	cfg := listenerDeliveryHandlerConfig{client: client, clock: retryClock, now: time.Now}
	supervisor := newRoleExecutorAttempts("executor-unavailable", cfg)
	configure := supervisor.configure
	configured := make(chan *bus.Client, 1)
	supervisor.configure = func(attempt *bus.Client) listenerDeliveryHandlerConfig {
		configured <- attempt
		return configure(attempt)
	}
	started := make(chan func(), 1)
	go func() { started <- supervisor.start(ctx) }()
	stop := testwait.Receive(t, "supervision to return without an executor connection", started)
	defer stop()
	retryClock.AwaitArmed(t, "failed executor dial to enter bounded backoff", 1)
	hold.Restore()
	testwait.Until(t, "ordinary listener client recovery without executor redial", func() (bool, bool) {
		connected := client.Connected()
		return connected, connected
	})
	item := contracts.Envelope{EventID: "evt-executor-unavailable", Topic: messages.Subject}
	if err := client.PublishCoreContext(ctx, item.Topic, item); err != nil {
		t.Fatal(err)
	}
	if _, err := messages.NextMsgWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	retryClock.Advance(time.Second)
	attempt := testwait.Receive(t, "executor attempt to connect after backoff", configured)
	testwait.Until(t, "executor attempt subscription after recovery", func() (bool, bool) {
		ready := attempt.CoreSubOK()
		return ready, ready
	})
	if err := attempt.Connection().FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
}
