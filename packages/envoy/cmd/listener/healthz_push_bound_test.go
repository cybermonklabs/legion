package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestHealthzConfirmsTheDurablesServerBinding(t *testing.T) {
	t.Parallel()
	const subject = "healthz.deliver.bound"
	for _, row := range []struct {
		name          string
		beforeConfirm func(t *testing.T, rig *receiverRig, regrant func())
		code          int
		role          string
		reported      string
	}{
		{
			name:          "still unbound at the second read",
			beforeConfirm: func(*testing.T, *receiverRig, func()) {},
			code:          http.StatusServiceUnavailable,
			reported:      "durable consumer unavailable: not bound to this listener's subscription",
		},
		{
			name: "bound again before the second read",
			beforeConfirm: func(t *testing.T, rig *receiverRig, regrant func()) {
				regrant()
				if err := rig.receiver.resubscribe(testwait.Context(t)); err != nil {
					t.Fatalf("subscribe again under the restored grant: %v", err)
				}
				awaitPushBound(t, rig.client, rig.consumer, true, "the new subscription to bind the durable")
			},
			code: http.StatusOK,
			role: listenerwire.RoleActive,
		},
		{
			name: "a standby before the second read",
			beforeConfirm: func(t *testing.T, rig *receiverRig, _ func()) {
				if err := rig.lease.Release(testwait.Context(t)); err != nil {
					t.Fatalf("release the lease: %v", err)
				}
				rig.awaitState(t, receiveStandby, 10*time.Second)
			},
			code: http.StatusOK,
			role: listenerwire.RoleStandby,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, public := testnats.User(t)
			granted := testnats.SubscribeGrantConfig(public, ">")
			server, uri := testnats.StartConfig(t, granted, []string{"-js"}, false)
			reload := func(config string) {
				t.Helper()
				if err := server.Reload(t, config); err != nil {
					t.Fatalf("reload the grant: %v", err)
				}
			}
			handle, _ := recordingHandler()
			rig := newReceiverRigAs(t, uri, uri, seed, "healthz-push-bound", "pod-a", handle, testReceiveTiming(), productionLeaseConfig())
			rig.lease.now = clocktest.New(time.Now()).Now
			config := natsgo.ConsumerConfig{Durable: rig.consumer, DeliverSubject: subject}
			applyListenerConsumerPolicy(&config)
			if _, err := rig.client.JS().AddConsumer(bus.Stream, &config); err != nil {
				t.Fatalf("create the durable: %v", err)
			}
			rig.lease.Start(context.Background(), nil)
			rig.receiver.Start(nil)
			rig.awaitState(t, receiveActive, 10*time.Second)
			awaitPushBound(t, rig.client, rig.consumer, true, "the subscription to bind the durable")

			deps := openHealthzDeps(t, rig.client, rig.receiver)
			fake := clocktest.New(time.Now())
			deps.clock = fake
			var state atomic.Pointer[listenerDeps]
			state.Store(deps)
			handler := healthzHandler(&state, nil, nil, nil)
			ask := func() <-chan *httptest.ResponseRecorder {
				return routeAnswer(t, handler, httptest.NewRequest(http.MethodGet, "/healthz", nil))
			}
			if code, body := firstReadyRead(t, testwait.Receive(t, "/healthz over the bound durable", ask()).Result()); code != http.StatusOK || body.Role != listenerwire.RoleActive {
				t.Fatalf("control: /healthz over the bound durable = %d %+v, want 200 active", code, body)
			}

			reload(testnats.SubscribeGrantConfig(public, "_INBOX.>"))
			awaitPushBound(t, rig.client, rig.consumer, false, "the server to drop the subscription the grant no longer allows")
			if report := rig.receiver.report(); report.State != receiveActive || !report.SubscriptionValid || report.Subject != subject {
				t.Fatalf("control: the receiver no longer counts its dropped subscription valid, so the row does not reach the server's answer: %+v", report)
			}

			answered := ask()
			confirmAt := fake.Now().Add(durableProbeConfirm)
			fake.AwaitArmedAt(t, "the wait before the second read", confirmAt)
			row.beforeConfirm(t, rig, func() { reload(granted) })
			fake.Set(confirmAt)
			code, body := firstReadyRead(t, testwait.Receive(t, "/healthz after the second read", answered).Result())
			if code != row.code || body.Role != row.role || row.reported != "" && body.Error != row.reported {
				t.Fatalf("/healthz = %d %+v, want %d, role %q and error %q", code, body, row.code, row.role, row.reported)
			}
		})
	}
}
