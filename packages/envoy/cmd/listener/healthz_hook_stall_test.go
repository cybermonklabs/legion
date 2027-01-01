package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var errHookStallRewatch = errors.New("rewatch interest cache: watch role claims KV bucket: context deadline exceeded")

func failReconnectHooks(t *testing.T, rig *receiverRig) {
	t.Helper()
	rig.client.AddReconnectHook(func(context.Context, *natsgo.Conn) error { return errHookStallRewatch })
	reconnectAndAwaitStall(t, rig)
}

func reconnectAndAwaitStall(t *testing.T, rig *receiverRig) {
	t.Helper()
	if err := rig.client.Conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect in place: %v", err)
	}
	testwait.Until(t, "the failed run of the reconnect hooks to be recorded", func() (string, bool) {
		stall, hookErr := rig.client.HookStall()
		return fmt.Sprintf("HookStall %v, %v", stall, hookErr), hookErr != nil
	})
	waitFor(t, "the pod to receive its durable on the client's connection", func() bool {
		report := rig.receiver.report()
		return report.State == receiveActive && report.SubscriptionValid
	})
}

func TestHealthzAnswersAHookStallPastTheRepairGrace(t *testing.T) {
	rig, clock, get := hookStallFixture(t, "hook-stall")
	if code, body := get(); code != http.StatusOK || body["status"] != "healthy" || body["role"] != "active" {
		t.Fatalf("/healthz before any reconnect = %d %v, want 200 healthy, role active", code, body)
	}

	clock.Advance(bus.RepairGrace)
	if stall, hookErr := rig.client.HookStall(); stall != 0 || hookErr != nil {
		t.Fatalf("HookStall a whole bus.RepairGrace after the first connection = %v %v, want 0 and no error", stall, hookErr)
	}
	if code, body := get(); code != http.StatusOK || body["status"] != "healthy" {
		t.Fatalf("/healthz a whole bus.RepairGrace after the first connection = %d %v, want 200 healthy", code, body)
	}

	failReconnectHooks(t, rig)
	if code, body := get(); code != http.StatusOK || body["status"] != "healthy" {
		t.Fatalf("/healthz with the rebuild failing under bus.RepairGrace = %d %v, want 200 healthy", code, body)
	}

	clock.Advance(bus.RepairGrace)
	code, body := get()
	if code != http.StatusOK || body["status"] != "degraded" || body["role"] != "active" {
		t.Fatalf("/healthz a whole bus.RepairGrace into the stall = %d %v, want 200 degraded, role active", code, body)
	}
	reported := fmt.Sprint(body["error"])
	if !strings.HasPrefix(reported, "KV watch rebuild unavailable: ") ||
		!strings.Contains(reported, errHookStallRewatch.Error()) || strings.Contains(reported, "cutover marker read") ||
		body["bucket"] != nil || body["key"] != nil {
		t.Fatalf("/healthz a whole bus.RepairGrace into the stall reported %v, want only the KV watch rebuild and %q with no marker bucket or key", body, errHookStallRewatch)
	}
	t.Logf("/healthz a whole bus.RepairGrace into the stall: %d %s", code, reported)
}

func hookStallFixture(t *testing.T, machineID string, options ...bus.ConnectOption) (*receiverRig, *clocktest.Fake, func() (int, map[string]any)) {
	t.Helper()
	clock := clocktest.New(time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC))
	options = append([]bus.ConnectOption{bus.WithReconnectErrClock(clock.Now)}, options...)
	rig, get := setupUnboundDurableFixture(t, machineID,
		func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() }, options...)
	return rig, clock, get
}

func TestHealthzReportsARecreatedDurableThroughAHookStall(t *testing.T) {
	rig, clock, get := hookStallFixture(t, "hook-stall-unbound")

	failReconnectHooks(t, rig)
	clock.Advance(bus.RepairGrace)
	if code, body := get(); code != http.StatusOK || body["status"] != "degraded" {
		t.Fatalf("/healthz a whole bus.RepairGrace into the stall, durable still bound = %d %v, want 200 degraded", code, body)
	}

	recreateListenerDurable(t, rig.client, rig.consumer)

	code, body := get()
	want := "durable consumer unavailable: " + errDurableUnbound.Error()
	if code != http.StatusServiceUnavailable || body["status"] != "unhealthy" || fmt.Sprint(body["error"]) != want {
		t.Fatalf("/healthz with the durable recreated a whole bus.RepairGrace into the stall = %d %v, want 503 unhealthy with error %q", code, body, want)
	}
	t.Logf("/healthz with the durable recreated a whole bus.RepairGrace into the stall: %d %s", code, fmt.Sprint(body["error"]))
}
