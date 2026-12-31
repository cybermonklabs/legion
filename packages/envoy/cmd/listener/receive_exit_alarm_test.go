package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheMonitorAlarmsAtExitOnlyWhenNoPodCanDeliver(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		alarm     bool
		reason    string
		leaseWait bool
	}{
		{name: "lease reads fail", alarm: true, reason: "read", leaseWait: true},
		{name: "lease takes fail", alarm: true, reason: "take", leaseWait: true},
		{name: "receive down without a holder", alarm: true, reason: "receive connection"},
		{name: "stale other holder", alarm: true, reason: "receive connection"},
		{name: "own expired record", alarm: true, reason: "receive connection"},
		{name: "holder preparing", alarm: true, reason: "read the durable consumer"},
		{name: "holder subscription refused", alarm: true, reason: "NATS refused the subscription"},
		{name: "holder waiting for a binding", alarm: true, reason: "binding"},
		{name: "active delivering"},
		{name: "active with a lost binding", alarm: true, reason: "not bound to this listener's subscription"},
		{name: "active with unread copies", alarm: true, reason: "interest copy has never been read"},
		{name: "standby behind a live holder"},
		{name: "without a lease and unavailable", alarm: true, reason: "read the durable consumer"},
		{name: "without a lease and receiving"},
		{name: "without a lease and disconnected", alarm: true, reason: "the receive connection is unavailable"},
	} {
		t.Run(row.name, func(t *testing.T) {
			const machineID = "monitor-exit-box"
			const instance = "monitor-exit-pod"
			uri := testnats.URL(t)
			handle, received := recordingHandler()
			relay := startListenerRelay(t, uri)
			rig := newReceiverRigVia(t, relay.relayed, uri, machineID, instance, handle, productionReceiveConfig(), productionLeaseConfig())
			logger := logging.NewWithWriter(machineID, rig.logs, logging.WithInstance(instance))
			rig.receiver.logger, rig.lease.logger = logger, logger
			start := time.Now()
			leaseClock := clocktest.New(start)
			rig.lease.now = leaseClock.Now
			advanceLease := row.leaseWait
			switch row.name {
			case "lease reads fail", "lease takes fail":
				kv := rig.lease.bucket()
				fault := &leaseFailureBucket{KeyValue: kv.WatchHandle()}
				rig.lease.kv = bus.NewKeyValue(kv.Legacy(), fault, kv.Streams())
				fault.failRead.Store(row.name == "lease reads fail")
				fault.failTake.Store(row.name == "lease takes fail")
				rig.lease.step()
			case "receive down without a holder", "stale other holder", "own expired record":
				if row.name != "receive down without a holder" {
					holder := "other-pod"
					if row.name == "own expired record" {
						holder = instance
					}
					putMachineLease(t, rig.lease.bucket(), machineID,
						fmt.Sprintf(`{"holder":%q,"boot":"prior","acquisition_id":"prior"}`, holder))
					rig.lease.step()
					leaseClock.Advance(leaseTTL)
				}
				rig.receiver.clientConn.Store(nil)
				setReceiveSignal(rig.lease, rig.receiver.receiveUp)
				rig.lease.step()
			case "holder preparing", "holder subscription refused", "holder waiting for a binding":
				rig.lease.step()
				rig.receiver.setState(receivePreparing)
				if row.name == "holder waiting for a binding" {
					rig.receiver.setState(receiveAwaitingBinding)
				} else {
					err := errors.New("read the durable consumer: test request unanswered")
					if row.name == "holder subscription refused" {
						err = fmt.Errorf("subscribe to the durable: %w", bus.ErrSubscriptionRefused)
					}
					rig.receiver.failed(time.Now().Add(-time.Second), err)
				}
			case "standby behind a live holder":
				other := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "live-holder", handle, testReceiveTiming(), productionLeaseConfig())
				other.awaitState(t, receiveActive, 10*time.Second)
				rig.lease.step()
				rig.receiver.failed(time.Now().Add(-time.Second), errors.New("this standby cannot prepare its durable"))
				if report := rig.receiver.report(); report.Deliverer || report.Lease.ActiveInstance != "live-holder" {
					t.Fatalf("control: the standby did not observe the live holder: %+v", report)
				}
				publishDurable(t, other.client, "delivered by the other pod")
				if got := testwait.Receive(t, "the live holder to deliver", received); got.data != "delivered by the other pod" {
					t.Fatalf("the live holder delivered %q", got.data)
				}
			case "active delivering", "active with a lost binding", "active with unread copies", "without a lease and receiving", "without a lease and disconnected":
				if strings.HasPrefix(row.name, "without a lease") {
					rig.receiver.lease = nil
				} else {
					rig.lease.Start(context.Background(), rig.receiver.receiveUp)
				}
				rig.receiver.Start(nil)
				rig.awaitState(t, receiveActive, 10*time.Second)
				publishDurable(t, rig.client, "delivered before the restart")
				if got := testwait.Receive(t, "the pod to deliver", received); got.data != "delivered before the restart" {
					t.Fatalf("the pod delivered %q", got.data)
				}
				if row.name == "active with a lost binding" {
					recreateListenerDurable(t, rig.client, rig.consumer)
					if report := rig.receiver.report(); report.State != receiveActive || !report.SubscriptionValid || !rig.receiver.receiveUp() {
						t.Fatalf("control: losing the durable binding also stopped the local subscription: %+v", report)
					}
				}
				if row.name == "active with unread copies" {
					rig.receiver.failed(time.Now().Add(-time.Second), errors.New("the interest copy has never been read"))
				}
				if row.name == "without a lease and disconnected" {
					relay.sever()
					testwait.Eventually(t, "the receive connection to go down", func() bool { return !rig.receiver.receiveUp() })
					if report := rig.receiver.report(); report.State != receiveActive || !report.SubscriptionValid || report.FailingReason != "" {
						t.Fatalf("control: losing the connection also ended the term or its subscription, or recorded a failure: %+v", report)
					}
				}
			case "without a lease and unavailable":
				rig.receiver.lease = nil
				rig.receiver.setState(receivePreparing)
				rig.receiver.failed(time.Now().Add(-time.Second), errors.New("read the durable consumer: test request unanswered"))
			}
			if got := durableAlarms(rig.logs); got != 0 {
				t.Fatalf("control: %d delivery alarms fired before the monitor started:\n%s", got, rig.logs.String())
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			monitorClock := clocktest.New(start)
			var probes atomic.Int32
			terminated := make(chan string, 1)
			done := make(chan struct{})
			stuck := errors.New("test: the listener copy cannot be rebuilt")
			var durableErr error
			go func() {
				defer close(done)
				runSelfHealthMonitor(ctx, monitorClock, logger,
					func() error {
						probes.Add(1)
						if rig.receiver.report().State == receiveActive && rig.receiver.receiveUp() {
							durableErr = rig.receiver.probe(ctx)
							if durableErr != nil {
								return durableErr
							}
						}
						return stuck
					},
					func(error) bool { return true },
					func() bool { return true },
					func() error { return stuck },
					func() {
						rig.receiver.terminate(durableErr, func() {
							logger.Info("monitor termination callback")
							terminated <- rig.logs.String()
						})
					},
					30*time.Second, 3)
			}()
			t.Cleanup(func() {
				cancel()
				testwait.Receive(t, "the exit-alarm monitor to stop", done)
			})
			for tick := 1; tick <= 3; tick++ {
				due := start.Add(time.Duration(tick) * 30 * time.Second)
				monitorClock.AwaitArmedAt(t, "the next monitor probe", due)
				if got := probes.Load(); got != int32(tick-1) {
					t.Fatalf("before tick %d the monitor made %d probes", tick, got)
				}
				select {
				case captured := <-terminated:
					t.Fatalf("the monitor terminated before its third failure:\n%s", captured)
				default:
				}
				if got := durableAlarms(rig.logs); got != 0 {
					t.Fatalf("%d delivery alarms fired before termination:\n%s", got, rig.logs.String())
				}
				if advanceLease {
					leaseClock.Advance(30 * time.Second)
				}
				monitorClock.Set(due)
			}
			captured := testwait.Receive(t, "the monitor termination callback", terminated)
			testwait.Receive(t, "the monitor to return at its threshold", done)
			if probes.Load() != 3 || !monitorClock.Now().Equal(start.Add(90*time.Second)) {
				t.Fatalf("the monitor did not terminate at three 30 s probes: probes=%d clock=%s", probes.Load(), monitorClock.Now())
			}
			threshold := strings.Index(captured, "self-health terminal failure threshold exceeded; terminating for restart")
			callback := strings.Index(captured, "monitor termination callback")
			if threshold < 0 || callback <= threshold {
				t.Fatalf("the monitor lost its threshold log before termination:\n%s", captured)
			}
			alarms := durableAlarmRecords(rig.logs)
			want := 0
			if row.alarm {
				want = 1
			}
			if len(alarms) != want {
				t.Fatalf("delivery alarms=%d, want %d before termination:\n%s", len(alarms), want, captured)
			}
			if !row.alarm {
				return
			}
			alarm := strings.Index(captured, "lease holder cannot deliver from the durable")
			if alarm <= threshold || alarm >= callback {
				t.Fatalf("the ERROR delivery alarm did not precede the terminate callback:\n%s", captured)
			}
			record := alarms[0]
			if record["machine_id"] != machineID || record["instance"] != instance || record["consumer"] != rig.consumer || !strings.Contains(fmt.Sprint(record["reason"]), row.reason) {
				t.Fatalf("the delivery alarm lost its receiver context or reason: %v", record)
			}
			waited, ok := record["waited_ms"].(float64)
			if !ok || waited < 0 || waited >= 135000 {
				t.Fatalf("the exit alarm did not report the failure duration before the normal 135 s alarm: %v", record)
			}
			if row.leaseWait && waited != 90000 {
				t.Fatalf("the exit alarm lost the lease failure's 90 s duration: %v", record)
			}
			if !row.leaseWait && (row.name == "holder preparing" || row.name == "holder subscription refused" || row.name == "without a lease and unavailable") && waited < 1000 {
				t.Fatalf("the exit alarm lost the durable failure's duration: %v", record)
			}
		})
	}
}
