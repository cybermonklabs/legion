//go:build envoy_observation_test

package main

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestRelayLiveDriverRejectsAStepWithAPendingCheck(t *testing.T) {
	rig := newObservedSocketRig(t)
	_, arm := rig.open(t, "ses_driver_pending")
	driver := newRelayLiveDriver(rig.at)
	if err := driver.add(arm); err != nil {
		t.Fatal(err)
	}
	after := arm.Seq
	for range 5 {
		after = stepObservedLiveDriver(t, rig, driver, after)
	}
	reached, release := holdObservedSocketVerdict(t, rig, arm.SessionID)
	moveObservedLiveDriver(t, rig, driver)
	testwait.Receive(t, "the driver's pending check to reach the real broker", reached)
	if err := driver.beginStep(); err == nil {
		t.Fatal("a second step started while the real verifier's verdict was held")
	}
	if !driver.now.Equal(rig.at.Add(5*time.Second)) || driver.pending[arm.SocketID] != 6 {
		t.Fatalf("the rejected step moved time or lost its pending completion: now %s, pending %v", driver.now, driver.pending)
	}
	release()
	settleObservedLiveDriver(t, rig, driver, after)
	driver.endStep(rig.at.Add(6 * time.Second))
}

func TestRelayLiveDriverKeepsReopenedInstancesSeparate(t *testing.T) {
	rig := newObservedSocketRig(t)
	conn, first := rig.open(t, "ses_driver_reopened")
	driver := newRelayLiveDriver(rig.at)
	if err := driver.add(first); err != nil {
		t.Fatal(err)
	}
	driver.sockets[first.SocketID].expectExit = true
	_ = conn.Close()
	oldExit := rig.control.Await(t, first.Seq, "the first socket's real watch exit", socketInstanceEvent(listenertest.EventSocketWatchExited, first.SocketID, 1))
	if err := driver.observe(oldExit); err != nil {
		t.Fatal(err)
	}
	_, second := rig.open(t, "ses_driver_reopened")
	if err := driver.add(second); err != nil {
		t.Fatal(err)
	}
	moveObservedLiveDriver(t, rig, driver)
	if err := driver.observe(oldExit); err != nil {
		t.Fatal(err)
	}
	if len(driver.pending) != 1 || driver.pending[second.SocketID] != 1 {
		t.Fatalf("the old socket's exit satisfied the reopened socket's check: %v", driver.pending)
	}
	completed := rig.control.Await(t, second.Seq, "the reopened socket's own completion", socketInstanceEvent(listenertest.EventSocketCheckCompleted, second.SocketID, 1))
	if err := driver.observe(completed); err != nil {
		t.Fatal(err)
	}
	if len(driver.pending) != 1 {
		t.Fatal("completion alone settled the watch before its next arm or exit")
	}
	settleObservedLiveDriver(t, rig, driver, completed.Seq)
	if len(driver.pending) != 0 {
		t.Fatalf("the reopened instance's own rearm did not settle its check: %v", driver.pending)
	}
	driver.endStep(rig.at.Add(time.Second))
}

func TestRelayLiveDriverStopsAfterAnUnsettledResult(t *testing.T) {
	for _, outcome := range []string{"context-ended", "broker-unavailable"} {
		t.Run(outcome, func(t *testing.T) {
			rig := newObservedSocketRig(t)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			rig.sockets.checkContext = func() (context.Context, context.CancelFunc) { return context.WithCancel(ctx) }
			_, arm := rig.open(t, "ses_driver_terminal")
			driver := newRelayLiveDriver(rig.at)
			if err := driver.add(arm); err != nil {
				t.Fatal(err)
			}
			after := arm.Seq
			for range 5 {
				after = stepObservedLiveDriver(t, rig, driver, after)
			}
			if outcome == "context-ended" {
				reached, release := holdObservedSocketVerdict(t, rig, arm.SessionID)
				defer release()
				moveObservedLiveDriver(t, rig, driver)
				testwait.Receive(t, "the pending verdict before cancellation", reached)
				cancel()
			} else {
				rig.broker.Answers("observed-token-"+arm.SessionID, func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) })
				moveObservedLiveDriver(t, rig, driver)
			}
			settleObservedLiveDriver(t, rig, driver, after)
			driver.endStep(rig.at.Add(6 * time.Second))
			if got := driver.sockets[arm.SocketID].result; got == nil || got.Outcome != outcome {
				t.Fatalf("terminal watch result = %+v, want %s", got, outcome)
			}
			if err := driver.beginStep(); err == nil {
				t.Fatal("a terminal real check allowed another clock move")
			}
		})
	}
}

func moveObservedLiveDriver(t *testing.T, rig *observedSocketRig, driver *relayLiveDriver) {
	t.Helper()
	if err := driver.beginStep(); err != nil {
		t.Fatal(err)
	}
	at := driver.now.Add(time.Second)
	if err := driver.phase(at, true); err != nil {
		t.Fatal(err)
	}
	rig.control.SetNamedClock(t, "token-lifecycle", at)
	if len(driver.pending) != 0 {
		t.Fatal("the selected proof crossed an unexpected token expiry")
	}
	if err := driver.phase(at, false); err != nil {
		t.Fatal(err)
	}
	rig.control.SetNamedClock(t, "socket-check", at)
}

func settleObservedLiveDriver(t *testing.T, rig *observedSocketRig, driver *relayLiveDriver, after uint64) uint64 {
	t.Helper()
	settled := rig.control.Await(t, after, "the driver's real check to complete and rearm or exit", func(event listenertest.Event) bool {
		if err := driver.observe(event); err != nil {
			t.Fatal(err)
		}
		return len(driver.pending) == 0
	})
	return settled.Seq
}

func stepObservedLiveDriver(t *testing.T, rig *observedSocketRig, driver *relayLiveDriver, after uint64) uint64 {
	t.Helper()
	moveObservedLiveDriver(t, rig, driver)
	after = settleObservedLiveDriver(t, rig, driver, after)
	driver.endStep(driver.now.Add(time.Second))
	return after
}
