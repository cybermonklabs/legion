package bus_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestEachCoreSubscriptionDeliversAfterALostConnection(t *testing.T) {
	t.Parallel()
	for _, replaced := range []bool{false, true} {
		t.Run(map[bool]string{false: "reconnect", true: "replacement"}[replaced], func(t *testing.T) {
			uri := testnats.URL(t)
			client, err := bus.Connect([]string{uri}, bustest.Answered(t)...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			publisher := testnats.Connect(t, uri)
			t.Cleanup(publisher.Close)
			var counts [2]atomic.Int32
			subjects := []string{"roles.send", "roles.read"}
			for i, subject := range subjects {
				if _, err := client.SubscribeCore(subject, func(*nats.Msg) { counts[i].Add(1) }, "listeners"); err != nil {
					t.Fatalf("subscribe %s: %v", subject, err)
				}
			}
			if err := client.Connection().FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			before := client.Connection()
			if replaced {
				before.Close()
			} else if err := before.ForceReconnect(); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the client to recover the connection", func() bool {
				conn := client.Connection()
				return client.Connected() && (conn != before || conn.Stats().Reconnects > 0)
			})
			waitFor(t, "both subjects to deliver again", func() bool {
				for _, subject := range subjects {
					if err := publisher.Publish(subject, nil); err != nil {
						t.Fatal(err)
					}
				}
				return counts[0].Load() > 0 && counts[1].Load() > 0
			})
		})
	}
}

//nolint:paralleltest // It changes NATS_NKEY_SEED.
func TestARefusalOfOneCoreSubjectLeavesTheOtherStanding(t *testing.T) {
	seed, public := testnats.User(t)
	const first, second = "roles.send", "roles.read"
	granted := testnats.SubscribeGrantConfig(public, first, second, "_INBOX.>")
	server, uri := testnats.StartConfig(t, granted, []string{"-js"}, false)
	t.Setenv("NATS_NKEY_SEED", seed)
	client, err := bus.Connect([]string{uri}, bustest.Answered(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	for _, subject := range []string{first, second} {
		if _, err := client.SubscribeCore(subject, func(*nats.Msg) {}, "listeners"); err != nil {
			t.Fatalf("subscribe %s: %v", subject, err)
		}
	}
	if err := client.Connection().FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	for _, allowed := range []string{first, second} {
		if err := server.Reload(t, testnats.SubscribeGrantConfig(public, allowed, "_INBOX.>")); err != nil {
			t.Fatal(err)
		}
		refused := first
		if allowed == first {
			refused = second
		}
		waitFor(t, "the refused subject to be marked separately", func() bool { return !client.CoreSubOK(refused) })
		if !client.CoreSubOK(allowed) {
			t.Fatalf("the refusal of %s marked %s refused too", refused, allowed)
		}
		if err := client.Connection().LastError(); !errors.Is(err, nats.ErrPermissionViolation) {
			t.Fatalf("last error %v, want a permission refusal", err)
		}
		server.Restart(t, granted)
		waitFor(t, "both subscriptions to be granted again", func() bool {
			return client.Connected() && client.CoreSubOK(first) && client.CoreSubOK(second)
		})
	}
}

func TestDrainFinishesWhatBothCoreSubscriptionsHold(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bustest.Answered(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	publisher := testnats.Connect(t, uri)
	t.Cleanup(publisher.Close)
	started, forwarded := make(chan string, 4), make(chan error, 4)
	for _, subject := range []string{"notifications.role.send", "notifications.role.read"} {
		if _, err := client.SubscribeCore(subject, func(msg *nats.Msg) {
			started <- msg.Subject
			if err := testwait.InHelper("bus", "this subscription to drain", msg.Sub.IsDraining); err != nil {
				forwarded <- err
				return
			}
			id := msg.Subject + string(msg.Data)
			item := contracts.Envelope{EventID: id, Source: "agent", SourceEventID: id, Topic: msg.Subject, DedupeKey: id,
				IssuedAt: 1, PayloadSummary: string(msg.Data), TraceID: id}
			forward, err := client.StartRequestStoredTo("notifications.agent.holder", item, bus.ForwardMsgID(id, "notifications.agent.holder"), testwait.UntilGiveUp(t), bus.Keep{})
			if err == nil {
				_, err = forward.Wait()
			}
			forwarded <- err
		}, "listeners"); err != nil {
			t.Fatalf("subscribe %s: %v", subject, err)
		}
	}
	if err := client.Connection().FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	for _, subject := range []string{"notifications.role.send", "notifications.role.read"} {
		for _, body := range []string{"first", "second"} {
			if err := publisher.Publish(subject, []byte(body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for range 2 {
		testwait.Receive(t, "each subscription to start its first delivery", started)
	}
	if err := client.Drain(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		select {
		case err := <-forwarded:
			if err != nil {
				t.Fatalf("forward during drain: %v", err)
			}
		default:
			t.Fatal("Drain closed before both subscriptions forwarded all their messages")
		}
	}
}

func TestDrainingOneCoreSubscriptionKeepsTheOtherAcrossConnectionReplacement(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := bus.Connect([]string{uri}, bustest.Answered(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	received := make(chan string, 4)
	subscribe := func(subject string) *nats.Subscription {
		t.Helper()
		sub, err := client.SubscribeCore(subject, func(msg *nats.Msg) { received <- msg.Subject }, "listeners")
		if err != nil {
			t.Fatal(err)
		}
		return sub
	}
	stopped := subscribe("roles.send")
	subscribe("roles.read")
	old := client.Connection()
	recovered := make(chan struct{}, 2)
	client.AddReconnectHook(func(context.Context, *nats.Conn) error {
		recovered <- struct{}{}
		return nil
	})
	old.Close()
	testwait.Receive(t, "both subscriptions to bind on the replacement", recovered)
	drained, err := client.DrainSubscription(stopped)
	if err != nil || drained == nil || drained == stopped {
		t.Fatalf("draining the original handle returned %p (%v), want its replacement", drained, err)
	}
	waitFor(t, "the current send subscription to finish draining", func() bool { return !drained.IsValid() })
	if client.CoreSubOK("roles.send") || !client.CoreSubOK("roles.read") {
		t.Fatal("draining send did not leave read standing alone")
	}
	client.Connection().Close()
	testwait.Receive(t, "the remaining subscription to bind again", recovered)
	if client.CoreSubOK("roles.send") {
		t.Fatal("recovery rebound the drained subject")
	}
	if err := client.Connection().FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	publisher := testnats.Connect(t, uri)
	t.Cleanup(publisher.Close)
	if err := publisher.Publish("roles.read", nil); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the remaining read subscription to deliver", received); got != "roles.read" {
		t.Fatalf("received %q, want roles.read", got)
	}
}
