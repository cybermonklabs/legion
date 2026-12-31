package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAnEndedTermsHandlerWaitIsReportedAndAlarmed(t *testing.T) {
	uri := testnats.URL(t)
	for _, row := range []struct {
		ending     string
		alarmAfter time.Duration
		alarms     int
		code       int
		status     string
	}{
		{ending: "handler finishes", alarmAfter: 300 * time.Millisecond, alarms: 2, code: http.StatusServiceUnavailable, status: "unhealthy"},
		{ending: "receiver stops", alarmAfter: 300 * time.Millisecond, alarms: 2, code: http.StatusServiceUnavailable, status: "unhealthy"},
		{ending: "handler finishes before the alarm", alarmAfter: productionReceiveConfig().alarmAfter, code: http.StatusOK, status: "degraded"},
	} {
		t.Run(row.ending, func(t *testing.T) {
			entered := make(chan struct{})
			released := make(chan struct{})
			handlerDone := make(chan struct{})
			handlerCtx := testwait.Context(t)
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(released) }) }
			var calls atomic.Int32
			received := make(chan receivedMessage, 64)
			timing := testReceiveTiming()
			timing.alarmAfter, timing.alarmEvery = row.alarmAfter, 200*time.Millisecond
			timing.settleCap = 500 * time.Millisecond
			leaseTiming := productionLeaseConfig()
			rig := newReceiverRig(t, uri, "box-ended-wait-"+strings.ReplaceAll(row.ending, " ", "-"), "pod-a", func(_ context.Context, msg *natsgo.Msg) {
				if calls.Add(1) == 1 {
					defer close(handlerDone)
					close(entered)
					<-released
				}
				if err := msg.AckSync(natsgo.Context(handlerCtx)); err != nil {
					t.Errorf("acknowledge %q: %v", msg.Data, err)
				}
				received <- describeReceived(msg)
			}, timing, leaseTiming)
			t.Cleanup(func() {
				release()
				select {
				case <-entered:
					testwait.ReceiveInCleanup(t, "the released handler to return", handlerDone)
				default:
				}
			})
			relays := &sessionRelays{delivery: &sessionDelivery{}, bindings: &bindEvidenceHolder{}, logger: logging.New("ended-wait")}
			rig.receiver.relays = relays
			leaseClock := clocktest.New(time.Now())
			rig.lease.now = leaseClock.Now
			health := healthzFor(t, rig.client, rig.receiver)
			rig.lease.Start(context.Background(), rig.receiver.receiveUp)
			rig.receiver.Start(nil)
			testwait.WithinPolling(t, 10*time.Second, 10*time.Millisecond, "the first term to receive and own the relays", func() bool {
				return rig.receiver.report().State == receiveActive && relays.owned.Load()
			})
			rig.receiver.mu.Lock()
			ended := rig.receiver.term
			rig.receiver.mu.Unlock()
			first := rig.lease.Status().Term
			publishDurable(t, rig.client, "in the ended handler")
			select {
			case <-entered:
			case <-testwait.Context(t).Done():
				t.Fatal("the handler never entered its release barrier")
			}
			if calls.Load() != 1 {
				t.Fatal("the held handler barrier was not activated exactly once")
			}
			t.Log("fault active: the first handler is held at its release barrier")

			leaseClock.Advance(leaseTiming.ttl - leaseTiming.margin)
			rig.lease.wake()
			testwait.WithinPolling(t, 5*time.Second, 5*time.Millisecond, "a new lease term while the ended handler remains held", func() bool {
				status := rig.lease.Status()
				return status.Holding && status.Term > first
			})
			testwait.WithinPolling(t, 5*time.Second, 5*time.Millisecond, "the ended receive term to close its intake", func() bool {
				select {
				case <-ended.closing:
					return true
				default:
					return false
				}
			})
			publishDurable(t, rig.client, "for the next term")
			assertWaiting := func() {
				t.Helper()
				if report := rig.receiver.report(); report.State != receiveStandby || report.SubscriptionValid || relays.owned.Load() || calls.Load() != 1 {
					t.Fatalf("the ended handler is held, but receiving or relaying resumed: report=%+v relaying=%v handlers=%d", report, relays.owned.Load(), calls.Load())
				}
				select {
				case <-ended.handled:
					t.Fatal("the ended handler finished before its release barrier opened")
				case <-ended.stopped:
					t.Fatal("the next term was allowed past the ended handler's wait")
				default:
				}
			}
			var code int
			var body map[string]any
			testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "/healthz to name the ended handler wait and its duration", func() bool {
				assertWaiting()
				code, body = health()
				reason := fmt.Sprint(body["error"])
				waited, _ := body["receive_failing_ms"].(float64)
				return strings.Contains(reason, "ended term") && strings.Contains(reason, "handler") && waited > 0
			})
			before, _ := body["receive_failing_ms"].(float64)
			testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "the ended handler wait to last longer and log each ERROR alarm due", func() bool {
				assertWaiting()
				return durableAlarms(rig.logs) >= row.alarms && rig.receiver.report().Failing > time.Duration(before+1)*time.Millisecond
			})
			alarms := durableAlarmRecords(rig.logs)
			for i, alarm := range alarms {
				waited, _ := alarm["waited_ms"].(float64)
				reason := fmt.Sprint(alarm["reason"])
				if waited < float64(timing.alarmAfter.Milliseconds()) || !strings.Contains(reason, "ended term") || !strings.Contains(reason, "handler") || alarm["consumer"] != rig.consumer {
					t.Fatalf("alarm %d = %v, want the ended handler wait at or after %s", i, alarm, timing.alarmAfter)
				}
				if i > 0 {
					previous, _ := alarms[i-1]["waited_ms"].(float64)
					if waited-previous+1 < float64(timing.alarmEvery.Milliseconds()) {
						t.Fatalf("alarms repeated after %v ms, before %s: %v", waited-previous, timing.alarmEvery, alarms)
					}
				}
			}
			code, body = health()
			after, _ := body["receive_failing_ms"].(float64)
			if code != row.code || body["status"] != row.status || body["role"] != "standby" || after <= before {
				t.Fatalf("/healthz during the wait, after %d alarms = %d %v, want %d %s, role standby and a wait longer than %v ms", len(alarms), code, body, row.code, row.status, before)
			}
			if status := rig.lease.Status(); !status.Holding || status.Term <= first {
				t.Fatalf("the alarm gave up the newer lease instead of waiting: %+v", status)
			}

			if row.ending == "receiver stops" {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				rig.receiver.Stop(ctx)
				if ctx.Err() != nil {
					t.Fatal("stopping did not end the reported handler wait")
				}
				if report := rig.receiver.report(); report.FailingReason != "" || report.Failing != 0 || report.Stuck || report.State != receiveStandby || relays.owned.Load() {
					t.Fatalf("the stopped receiver kept the ended handler wait: %+v relaying=%v", report, relays.owned.Load())
				}
				if calls.Load() != 1 {
					t.Fatal("stopping started another handler while the ended handler was held")
				}
				release()
			} else {
				release()
				testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "the new term to receive and own the relays after the handler ends", func() bool {
					return rig.receiver.report().State == receiveActive && relays.owned.Load()
				})
				for _, want := range []string{"in the ended handler", "for the next term"} {
					if message := awaitReceived(t, received, 5*time.Second, want); message.data != want {
						t.Fatalf("received %q, want %q", message.data, want)
					}
				}
				code, body = health()
				if code != http.StatusOK || body["status"] != "healthy" || body["role"] != "active" || body["receive_failing_ms"] != nil || strings.Contains(fmt.Sprint(body["error"]), "ended term") {
					t.Fatalf("/healthz after the ended handler finishes = %d %v, want healthy active with no handler wait", code, body)
				}
			}
			select {
			case <-ended.handled:
			case <-testwait.Context(t).Done():
				t.Fatal("the released handler never finished")
			}
		})
	}

	t.Run("already completed handler", func(t *testing.T) {
		logs := &cmdtest.LockedBuffer{}
		timing := testReceiveTiming()
		timing.alarmAfter = 0
		receiver := &durableReceiver{durableReceiverOptions: durableReceiverOptions{logger: logging.NewWithWriter("completed-handler", logs), timing: timing}}
		term := &receiveTerm{closing: make(chan struct{}), handled: make(chan struct{})}
		close(term.handled)
		receiver.endLost(context.Background(), term)
		if report := receiver.report(); report.Failing != 0 || report.FailingReason != "" || durableAlarms(logs) != 0 {
			t.Fatalf("an already completed handler was reported as waiting: %+v alarms=%v", report, durableAlarmRecords(logs))
		}
	})
}
