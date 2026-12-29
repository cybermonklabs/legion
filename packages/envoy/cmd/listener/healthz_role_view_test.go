package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func healthzRoleViewRig(t *testing.T, consumer string) (func() (int, map[string]any), *store.Registry, *bus.Client) {
	t.Helper()
	client := setupTestNATS(t)
	bindBoundDurable(t, client, consumer, func(msg *natsgo.Msg) { _ = msg.Ack() })
	ctx := testwait.Context(t)
	registry, err := store.Open(ctx, client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open interest registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	sessions, err := session.OpenSessionRegistry(ctx, client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	if err := registry.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for the registry's caches: %v", err)
	}
	if err := sessions.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for the session cache: %v", err)
	}
	var state atomic.Pointer[listenerDeps]
	state.Store(&listenerDeps{client: client, registry: registry, sessions: sessions, caches: listenerCaches(registry, sessions, nil, nil), consumer: consumer})
	handler := healthzHandler(&state, nil, nil, nil)
	get := func() (int, map[string]any) {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		var body map[string]any
		_ = json.Unmarshal(recorder.Body.Bytes(), &body)
		return recorder.Code, body
	}
	if code, body := get(); code != http.StatusOK || body["status"] != "healthy" {
		t.Fatalf("the rig's own /healthz = %d %v, want 200 healthy", code, body)
	}
	return get, registry, client
}

func TestHealthzReportsTheConsumerNamesUnknownWhenTheDurableReadFails(t *testing.T) {
	t.Parallel()
	const consumer = "listener-healthz-names-unknown"
	get, _, client := healthzRoleViewRig(t, consumer)
	if code, body := get(); code != http.StatusOK || body["consumer_names"] != "fixed" {
		t.Fatalf("control: /healthz = %d %v; want 200 with consumer_names fixed", code, body)
	}
	if err := client.JS().DeleteConsumer(bus.Stream, consumer); err != nil {
		t.Fatal(err)
	}
	code, body := get()
	why, _ := body["consumer_names_unknown"].(string)
	if code != http.StatusServiceUnavailable || body["consumer_names"] != "UNKNOWN" || !strings.Contains(why, "durable consumer") || !strings.Contains(why, "fixed") {
		t.Fatalf("/healthz after the durable's read failed = %d %v; want 503 with consumer_names UNKNOWN naming the failed read and the configured mode", code, body)
	}
}

func breakRoleClaimView(t *testing.T, registry *store.Registry) {
	t.Helper()
	refuseRoleClaimView(t, registry)
	if _, err := registry.RolesHeldBy("ses_healthz_role_view"); err == nil {
		t.Fatal("the role claim view still answers a read, so /healthz has nothing to report")
	}
}

func TestHealthzReportsARoleClaimViewThatCompletesNoScanDegraded(t *testing.T) {
	t.Parallel()
	get, registry, _ := healthzRoleViewRig(t, "listener-healthz-role-view")
	breakRoleClaimView(t, registry)

	code, body := get()
	if code != http.StatusOK || body["status"] != "degraded" {
		t.Fatalf("/healthz over a role claim view that completed no scan = %d %v, want 200 degraded", code, body)
	}
	reported := fmt.Sprint(body["error"])
	if !strings.Contains(reported, "role claim view unavailable") || !strings.Contains(reported, store.ErrRoleViewNotReady.Error()) {
		t.Fatalf("/healthz degraded with error %q, want it naming the role claim view and %q", reported, store.ErrRoleViewNotReady)
	}
	for _, field := range []string{"session_cache_ready", "session_cache_size", "ci_cache", "num_pending", "num_ack_pending"} {
		if _, ok := body[field]; !ok {
			t.Errorf("the degraded answer %v has no %s; a reader of that field loses it while the view fills", body, field)
		}
	}
}

func TestHealthzStillReportsALostDurableWhileTheRoleClaimViewIsIncomplete(t *testing.T) {
	t.Parallel()
	const consumer = "listener-healthz-role-view-durable"
	get, registry, client := healthzRoleViewRig(t, consumer)
	breakRoleClaimView(t, registry)
	ctx, cancel := clock.WithShownDeadline(testwait.Context(t))
	defer cancel()
	if err := client.JS().DeleteConsumer(bus.Stream, consumer, natsgo.Context(ctx)); err != nil {
		t.Fatalf("delete the durable: %v", err)
	}

	code, body := get()
	if code != http.StatusServiceUnavailable || body["status"] != "unhealthy" {
		t.Fatalf("/healthz with the durable gone and the role claim view incomplete = %d %v, want 503 unhealthy", code, body)
	}
	if reported := fmt.Sprint(body["error"]); !strings.Contains(reported, "durable consumer unavailable") {
		t.Fatalf("/healthz answered %q, want it naming the durable consumer: the lost durable is the fault that does not repair itself", reported)
	}
}
