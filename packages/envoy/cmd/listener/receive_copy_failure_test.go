package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestUnreadCopyFailureKeepsItsAlarmBoundAndRepeat(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"copies read", "term cancelled"} {
		t.Run(end, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				logs := &cmdtest.LockedBuffer{}
				var read atomic.Bool
				var calls atomic.Int32
				receiver := &durableReceiver{durableReceiverOptions: durableReceiverOptions{
					consumer: "listener-copy-alarm",
					logger:   logging.NewWithWriter("copy-alarm", logs),
					timing:   productionReceiveConfig(),
					unreadCopies: func() error {
						calls.Add(1)
						if read.Load() {
							return nil
						}
						return errors.New("the session copy has never been read")
					},
				}}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				stop := receiver.followCopies(ctx)
				defer stop()
				synctest.Wait()
				if waited, reason := receiver.copyFailure.status(time.Now()); waited != 0 || !strings.Contains(reason, "session copy") {
					t.Fatalf("the first unread copy was not recorded immediately: waited=%s reason=%q", waited, reason)
				}
				testwait.Idle(t, 134*time.Second, "the production copy alarm waits 135 seconds from the first unread copy")
				synctest.Wait()
				receiver.succeeded()
				if waited, reason := receiver.copyFailure.status(time.Now()); waited != 134*time.Second || !strings.Contains(reason, "session copy") {
					t.Fatalf("successful durable preparation erased or restarted the copy failure: waited=%s reason=%q", waited, reason)
				}
				if alarms := durableAlarmRecords(logs); len(alarms) != 0 {
					t.Fatalf("the copy alarm fired before 135 seconds: %v", alarms)
				}
				testwait.Idle(t, time.Second, "the next copy poll reaches the 135-second production alarm bound")
				synctest.Wait()
				if alarms := durableAlarmRecords(logs); len(alarms) != 1 || alarms[0]["waited_ms"] != float64(135000) || !strings.Contains(fmt.Sprint(alarms[0]["reason"]), "session copy") {
					t.Fatalf("the copy alarm did not fire once at 135 seconds: %v", alarms)
				}
				testwait.Idle(t, 299*time.Second, "the copy alarm repeats only after the production five-minute interval")
				synctest.Wait()
				if alarms := durableAlarmRecords(logs); len(alarms) != 1 {
					t.Fatalf("the copy alarm repeated before five minutes: %v", alarms)
				}
				testwait.Idle(t, time.Second, "the next copy poll reaches five minutes since the first alarm")
				synctest.Wait()
				if alarms := durableAlarmRecords(logs); len(alarms) != 2 || alarms[1]["waited_ms"] != float64(435000) {
					t.Fatalf("the copy alarm did not repeat after five minutes with the original duration: %v", alarms)
				}
				if end == "copies read" {
					read.Store(true)
					testwait.Idle(t, time.Second, "the next copy poll observes both first reads completed")
				} else {
					cancel()
				}
				synctest.Wait()
				if waited, reason := receiver.copyFailure.status(time.Now()); waited != 0 || reason != "" {
					t.Fatalf("%s left the copy failure standing: waited=%s reason=%q", end, waited, reason)
				}
				last := calls.Load()
				testwait.Idle(t, 10*time.Minute, "a completed copy observer has no timer or repeat alarm after the five-minute repeat interval")
				synctest.Wait()
				if calls.Load() != last || durableAlarms(logs) != 2 {
					t.Fatalf("%s did not stop the copy observer: calls %d to %d, alarms %v", end, last, calls.Load(), durableAlarmRecords(logs))
				}
			})
		})
	}
}

func TestUnreadCopiesStayReportedWhileTheReceiverDelivers(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"holder", "without a lease", "standby behind a live holder", "receiver stops"} {
		t.Run(row, func(t *testing.T) {
			uri := testnats.URL(t)
			handle, received := recordingHandler()
			timing := testReceiveTiming()
			timing.durablePoll = 10 * time.Millisecond
			timing.alarmAfter, timing.alarmEvery = time.Hour, time.Hour
			rig := newReceiverRig(t, uri, "copy-failure-box", "copy-failure-pod", handle, timing, productionLeaseConfig())
			rig.lease.now = clocktest.New(time.Now()).Now
			var read atomic.Bool
			var calls atomic.Int32
			rig.receiver.unreadCopies = func() error {
				calls.Add(1)
				if read.Load() {
					return nil
				}
				return errors.New("the interest copy has never been read")
			}
			if row == "without a lease" {
				rig.receiver.lease = nil
			}
			if row == "standby behind a live holder" {
				other := startReceiverRigOnHeldLeaseClock(t, uri, "copy-failure-box", "live-copy-holder", handle, testReceiveTiming(), productionLeaseConfig())
				other.awaitState(t, receiveActive, 10*time.Second)
				rig.lease.step()
			}
			if row != "without a lease" {
				rig.lease.Start(context.Background(), rig.receiver.receiveUp)
			}
			rig.receiver.Start(nil)
			if row == "standby behind a live holder" {
				testwait.Until(t, "the standby to confirm the live holder", func() (leaseStatus, bool) {
					status := rig.lease.Status()
					return status, status.ActiveInstance == "live-copy-holder"
				})
				publishDurable(t, rig.client, "delivered by the ready holder")
				testwait.Receive(t, "the other holder to deliver", received)
				if report := rig.receiver.report(); calls.Load() != 0 || report.FailingReason != "" {
					t.Fatalf("the standby recorded its own unread-copy failure: calls=%d report=%+v", calls.Load(), report)
				}
				rig.receiver.terminate(nil, func() {})
				if durableAlarms(rig.logs) != 0 {
					t.Fatalf("the standby alarmed while another pod delivered:\n%s", rig.logs.String())
				}
				return
			}
			rig.awaitState(t, receiveActive, 10*time.Second)
			publishDurable(t, rig.client, "agent and role delivery remains active")
			if message := testwait.Receive(t, "the active receiver to deliver while its copies are unread", received); message.data != "agent and role delivery remains active" {
				t.Fatalf("the receiver delivered %q", message.data)
			}
			testwait.Until(t, "the active receiver to report its unread copy", func() (receiveReport, bool) {
				report := rig.receiver.report()
				return report, strings.Contains(report.FailingReason, "interest copy") && report.Failing > 0
			})
			get := healthzFor(t, rig.client, rig.receiver)
			if code, body := get(); code != http.StatusOK || body["status"] != "degraded" || !strings.Contains(fmt.Sprint(body["error"]), "interest copy") || body["receive_failing_ms"] == nil {
				t.Fatalf("active receiver /healthz hid its unread-copy failure: %d %v", code, body)
			}
			before := rig.receiver.report().Failing
			rig.receiver.succeeded()
			if row != "without a lease" {
				rig.lease.step()
			}
			if report := rig.receiver.report(); report.State != receiveActive || !report.SubscriptionValid || report.Failing < before || !strings.Contains(report.FailingReason, "interest copy") || report.Stuck || report.Refused {
				t.Fatalf("a successful durable or lease operation cleared the copy failure or stopped receiving: %+v", report)
			}
			if row == "receiver stops" {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				rig.receiver.Stop(ctx)
				if report := rig.receiver.report(); report.FailingReason != "" || report.Failing != 0 {
					t.Fatalf("stopping the receiver left its unread-copy failure standing: %+v", report)
				}
				return
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			terminated := make(chan string, 1)
			done := make(chan struct{})
			stuck := errors.New("test: the unread copy cannot be rebuilt")
			go func() {
				defer close(done)
				runSelfHealthMonitor(ctx, clock.Real(), rig.receiver.logger,
					func() error { return stuck }, func(error) bool { return true }, rig.client.Connected,
					func() error { return stuck }, func() {
						rig.receiver.terminate(nil, func() { terminated <- rig.logs.String() })
					}, time.Millisecond, 3)
			}()
			t.Cleanup(func() {
				cancel()
				testwait.ReceiveInCleanup(t, "the copy-failure monitor to stop", done)
			})
			captured := testwait.Receive(t, "the monitor to alarm before terminating the active receiver", terminated)
			testwait.Receive(t, "the copy-failure monitor to return", done)
			alarms := durableAlarmRecords(rig.logs)
			if len(alarms) != 1 || !strings.Contains(fmt.Sprint(alarms[0]["reason"]), "interest copy") || !strings.Contains(captured, "lease holder cannot deliver from the durable") {
				t.Fatalf("the active receiver exited before its copy failure alarm was logged: %v\n%s", alarms, captured)
			}
			read.Store(true)
			testwait.Until(t, "the first copy read to clear the independent failure", func() (receiveReport, bool) {
				report := rig.receiver.report()
				return report, report.FailingReason == "" && report.Failing == 0
			})
			if code, body := get(); code != http.StatusOK || body["status"] != "healthy" || body["receive_failing_ms"] != nil {
				t.Fatalf("the completed first read left /healthz degraded: %d %v", code, body)
			}
			publishDurable(t, rig.client, "delivery after both copies were read")
			testwait.Receive(t, "receiving to continue after the first reads", received)
		})
	}
}
