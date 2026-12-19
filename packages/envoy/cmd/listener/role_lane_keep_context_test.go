package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func handlerKeepEndsAtKeepBy(t *testing.T) {
	// The stop's 1.75-second keep deadline (keepBy, on the forwarder's clock) is each row's subject.
	for _, site := range []string{"enqueue_failed_acquire", "publish_hold_bound", "hold_failed_acquire", "hold_next_attempt_bound", "delayed_retry_bound", "parked_shutdown", "stopped_first_delivery"} {
		t.Run(site, func(t *testing.T) {
			prefix := "handler_keep_ends_at_keepBy/" + site
			proxy := startStallProxy(t, testnats.URL(t))
			client, err := bus.ConnectOwningStream([]string{proxy.url}, heldClient(t, bus.WithReplicas(1))...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			harness := newListenerDeliveryHarnessOn(t, client)
			role := "handler-keep-" + site
			cfg := harness.config
			holdDeliveryBounds(&cfg)
			item, msg := laneMessage(t, role, prefix)
			began, ended := make(chan struct{}), make(chan struct{})
			var beginOnce, endOnce sync.Once
			proxy.stallWith(func(op natsClientOp) stallAct {
				if op.subject() == bus.KeptRoleSubject(role) {
					beginOnce.Do(func() { close(began) })
					return stallWithholdAnswer
				}
				return stallPass
			})
			realKeep := cfg.keepPublish
			cfg.keepPublish = func(ctx context.Context, subject string, envelope contracts.Envelope, id string, keep bus.Keep) (bus.StoredAck, error) {
				ack, err := realKeep(ctx, subject, envelope, id, keep)
				if envelope.EventID == item.EventID {
					endOnce.Do(func() { close(ended) })
				}
				return ack, err
			}
			app := clocktest.New(time.Now())
			cfg.now = app.Now
			if site == "delayed_retry_bound" || site == "parked_shutdown" {
				cfg.clock = app
			}
			f := newRoleForwarderLimited(cfg, 1)
			cleanupRoleForwarder(t, f)
			cfg.roleForwards = f
			probe := exceptionProbe(t, harness.client)
			held := roleHeld{since: app.Now()}
			if site == "publish_hold_bound" || site == "hold_next_attempt_bound" {
				held.since = app.Now().Add(-roleHoldBound)
			}
			var handler func()
			releaseBlocker := func() {}
			switch site {
			case "enqueue_failed_acquire":
				if !f.acquire() {
					t.Fatal(prefix + ": reserve blocker")
				}
				releaseBlocker = sync.OnceFunc(f.release)
				handler = func() { f.enqueue(roleForward{item: item, sessionID: "ses_keep_enqueue", held: held}) }
			case "hold_failed_acquire":
				if !f.acquire() {
					t.Fatal(prefix + ": reserve blocker")
				}
				releaseBlocker = sync.OnceFunc(f.release)
				handler = func() { f.hold(item, "", held, notSentForward) }
			case "publish_hold_bound":
				handler = func() { f.enqueue(roleForward{item: item, sessionID: "ses_keep_bound", held: held}) }
			case "hold_next_attempt_bound", "delayed_retry_bound":
				handler = func() { f.hold(item, "", held, notSentForward) }
			case "parked_shutdown":
				if !f.acquire() {
					t.Fatal(prefix + ": reserve parked message")
				}
				held.slot = true
				f.stopHolding()
				handler = func() { f.hold(item, "", held, notSentForward) }
			case "stopped_first_delivery":
				f.stopHolding()
				handler = func() { deliverRoleMessage(f.stopCtx, cfg, item, roleHeld{}) }
			}
			lane := laneOnHarness(t, harness, func(_ *nats.Msg) { handler() }, f)
			t.Cleanup(releaseBlocker)
			publisher := testnats.Connect(t, proxy.url)
			t.Cleanup(publisher.Close)
			if err := publisher.Publish(item.Topic, msg.Data); err != nil {
				t.Fatal(err)
			}
			if err := publisher.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			switch site {
			case "enqueue_failed_acquire", "hold_failed_acquire":
				waitFor(t, prefix+": actual failed-acquire branch", func() bool { return len(linesIn(harness.logs.String(), roleLaneFullLine, nil)) == 1 })
				f.stopHolding()
				testwait.Receive(t, prefix+": failed acquire reached its real keep before capacity is released", began)
				releaseBlocker()
			case "delayed_retry_bound":
				app.AwaitArmedAt(t, prefix+": held retry timer", app.Now().Add(roleHoldFirst))
				app.Set(held.since.Add(roleHoldBound + time.Nanosecond))
			case "parked_shutdown":
				waitFor(t, prefix+": actual parked message", func() bool { return countLogged(harness.logs.String(), roleParkedLine, item.EventID) == 1 })
				select {
				case <-began:
					t.Fatal(prefix + ": parked keep began before keepHeldNow")
				default:
				}
			}
			if site != "enqueue_failed_acquire" && site != "hold_failed_acquire" && site != "parked_shutdown" && site != "stopped_first_delivery" {
				testwait.Receive(t, prefix+": real keep attempt whose answer is withheld", began)
			}
			f.stopHolding()
			keepBy := f.keepHeldNow().Add(-roleStopLineReserve)
			if site == "parked_shutdown" || site == "stopped_first_delivery" {
				testwait.Receive(t, prefix+": real keep attempt after its stop release", began)
			}
			// On app, the clock of delayed_retry_bound and parked_shutdown, the stop's deadline ends
			// a keep only where the row moves app there; heldBounds, every other site's, ends the
			// handler's keeps at keepBy on a real timer.
			if site == "delayed_retry_bound" || site == "parked_shutdown" {
				app.AwaitArmedAt(t, prefix+": the stop's deadline for the keep", keepBy)
				app.Set(keepBy)
			}
			testwait.Receive(t, prefix+": actual keep operation to end before the proxy releases its answer", ended)
			if !f.pending.wait(testwait.Context(t)) {
				t.Fatal(prefix + ": callback or slot ownership did not complete at keepBy")
			}
			if f.outstanding() != 0 {
				t.Fatalf("%s: outstanding=%d after keepBy", prefix, f.outstanding())
			}
			ends := linesIn(harness.logs.String(), roleHeldUnkeptLine, map[string]any{"event_id": item.EventID})
			if len(ends) != 1 || ends[0]["delivery_status"] != roleStopUnknownStatus {
				t.Fatalf("%s: actual keep end=%v, want one stop_unknown before answer release", prefix, ends)
			}
			d := lane.client.BeginRoleLaneDrain(time.Second)
			testwait.Receive(t, prefix+": role count after the handler's own end", d.CountReady)
			if n, measured := d.Untaken(); !measured || n != 0 {
				t.Fatalf("%s: handler-owned message entered U=%d measured=%t", prefix, n, measured)
			}
			noException(t, probe)
		})
	}
}

func stoppedRedeliveryKeepsWithLiveHandlerContext(t *testing.T) {
	harness := newListenerDeliveryHarness(t)
	cfg := wireTestRoleForwarder(t, harness.config)
	f := cfg.roleForwards
	if !f.acquire() {
		t.Fatal("stopped_redelivery_keeps_despite_a_canceled_attempt_context: reserve a slot")
	}
	f.stopHolding()
	item, _ := laneMessage(t, "stopped-redelivery-context", "stopped-redelivery-context")
	probe := exceptionProbe(t, harness.client)
	deliverRoleMessage(f.stopCtx, cfg, item, roleHeld{slot: true})
	f.settled(t)
	if got := countLogged(harness.logs.String(), keptLine, item.EventID); got != 1 {
		t.Fatalf("stopped_redelivery_keeps_despite_a_canceled_attempt_context: stored kept outcome=%d, want one despite the canceled attempt", got)
	}
	if got := storedOnSubjects(t, harness.client, bus.KeptRoleSubject("stopped-redelivery-context"), ""); got != 1 {
		t.Fatalf("stopped_redelivery_keeps_despite_a_canceled_attempt_context: stored kept copies=%d, want one", got)
	}
	if f.outstanding() != 0 || countLogged(harness.logs.String(), roleHeldUnkeptLine, item.EventID) != 0 {
		t.Fatal("stopped_redelivery_keeps_despite_a_canceled_attempt_context: stopped redelivery lost its slot or ended under the stop rule")
	}
	noException(t, probe)
}
