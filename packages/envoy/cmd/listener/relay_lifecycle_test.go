package main

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestProductionObservationRefusesClockSettingsAndLifecycleSelection(t *testing.T) {
	old := relayLifecycleBuild
	t.Cleanup(func() { relayLifecycleBuild = old })
	relayLifecycleBuild = ""
	for _, setting := range []string{"ENVOY_OBSERVATION_ADDR", "ENVOY_OBSERVATION_HOLD", "ENVOY_OBSERVATION_CLOCK_START", "ENVOY_OBSERVATION_KEPT_WALKS_CLOCK"} {
		if err := refuseProductionObservation(func(name string) (string, bool) { return "", name == setting }, nil); err == nil {
			t.Fatalf("the production startup accepted %s even when empty", setting)
		}
	}
	if err := refuseProductionObservation(func(string) (string, bool) { return "", false }, nil); err != nil {
		t.Fatalf("ordinary production startup: %v", err)
	}
	for _, value := range []string{"controlled", "unknown"} {
		relayLifecycleBuild = value
		if err := refuseProductionObservation(func(string) (string, bool) { return "", false }, nil); err == nil {
			t.Fatalf("the production startup accepted lifecycle selection %q", value)
		}
	}
}

func TestRelayLifecycleWaitArmsKeepCancellationOffSemanticTime(t *testing.T) {
	t.Parallel()
	if got := listenerDeadlineWaitArm("brokerTokenGiveUpBuild", ""); got != nil {
		t.Fatal("the unset broker override replaced its existing timeout composition")
	}
	for _, name := range []string{"brokerTokenGiveUpBuild", "relaySocketCheckWaitBuild"} {
		arm := listenerDeadlineWaitArm(name, "none")
		parent, stop := context.WithCancel(testwait.Context(t))
		ctx, cancel := arm(parent, time.Nanosecond)
		if err := ctx.Err(); err != nil {
			t.Fatalf("%s=none ended: %v", name, err)
		}
		if deadline, ok := ctx.Deadline(); ok {
			if parentDeadline, bounded := parent.Deadline(); !bounded || !deadline.Equal(parentDeadline) {
				t.Fatalf("%s=none introduced deadline %s", name, deadline)
			}
		}
		stop()
		testwait.Receive(t, "the parent to cancel the unbounded arm", ctx.Done())
		cancel()
	}
	testwait.Bubble(t, func(t testing.TB) {
		start := time.Now()
		ctx, cancel := listenerRelaySocketCheckContext("")()
		defer cancel()
		if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(start.Add(10*time.Second)) {
			t.Fatalf("the unset socket check deadline = %s, bounded %t; want %s", deadline, ok, start.Add(10*time.Second))
		}
	})
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	ctx, cancel := listenerRelaySocketCheckContext(past)()
	defer cancel()
	testwait.Receive(t, "the explicit real deadline", ctx.Done())
	if ctx.Err() != context.DeadlineExceeded {
		t.Fatalf("the explicit deadline ended with %v", ctx.Err())
	}
}

func TestRelayLifecycleWaitArmsRejectInvalidDeadlines(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"brokerTokenGiveUpBuild", "relaySocketCheckWaitBuild"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Error("an invalid deadline was accepted")
				}
			}()
			listenerDeadlineWaitArm(name, "ten seconds")
		})
	}
}

func TestRelayReceiptBuildWaitReachesTheOwnersFirstReceiptTimer(t *testing.T) {
	old := relayReceiptWaitBuild
	t.Cleanup(func() { relayReceiptWaitBuild = old })
	for _, row := range []struct {
		name, value string
		wait        time.Duration
	}{
		{name: "default", wait: 3 * time.Second},
		{name: "selected", value: "11s", wait: 11 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			relayReceiptWaitBuild = row.value
			rig, fake := newRelayRigOnFakeClock(t)
			const session = "ses_receipt_build_wait"
			standIn := startSessionStandIn(t, rig.url, session, nil)
			rig.subscribe(t, consumerRegistration(session, "epoch-1"))
			item, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(session))
			frame := standIn.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{frame}, item)
			fake.AwaitArmedAt(t, "the owner's selected receipt deadline", fake.Now().Add(row.wait))
		})
	}
}

func TestRelaySocketPongFloorDoesNotParkItsCheckInterval(t *testing.T) {
	oldFloor, oldCheck := relaySocketPongFloorBuild, relaySocketCheckBuild
	t.Cleanup(func() { relaySocketPongFloorBuild, relaySocketCheckBuild = oldFloor, oldCheck })
	relaySocketCheckBuild = "1s"
	for _, row := range []struct {
		floor string
		want  time.Duration
	}{
		{want: 10 * time.Second},
		{floor: "2h0m0s", want: 2 * time.Hour},
	} {
		relaySocketPongFloorBuild = row.floor
		sockets := newRelaySockets(nil, nil, nil)
		if got := sockets.pongWait(); got != row.want {
			t.Fatalf("floor %q yields pong wait %s, want %s", row.floor, got, row.want)
		}
		if sockets.relaySocketCheckEvery != time.Second {
			t.Fatalf("floor %q parked the check interval at %s", row.floor, sockets.relaySocketCheckEvery)
		}
	}
}
