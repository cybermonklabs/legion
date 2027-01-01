package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

func TestAMissingBucketDoesNotHideAnotherFailureFromHealthz(t *testing.T) {
	client := setupTestNATS(t)
	rig := startReceiverRigOnHeldLeaseClock(t, client.Conn.ConnectedUrl(), "healthz-missing-bucket", "pod-a",
		func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() }, testReceiveTiming(), testLeaseTiming())
	rig.awaitState(t, receiveActive, 10*time.Second)
	subscribeRoleLane(t, client)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open interest registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := registry.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for the registry's caches: %v", err)
	}
	if err := sessions.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for the session cache: %v", err)
	}
	missing := &missingBuckets{}
	var state atomic.Pointer[listenerDeps]
	state.Store(&listenerDeps{client: client, roleLane: client, registry: registry, sessions: sessions, caches: listenerCaches(registry, sessions, nil, missing), receiver: rig.receiver})
	handler := healthzHandler(&state, missing, nil, nil)
	get := func() (int, map[string]any) {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		var body map[string]any
		_ = json.Unmarshal(recorder.Body.Bytes(), &body)
		return recorder.Code, body
	}

	if err := client.JS().DeleteKeyValue(bus.SessionBucket); err != nil {
		t.Fatalf("delete the session bucket: %v", err)
	}
	checkCopiedBuckets(context.Background(), logging.NewWithWriter("test-machine", &cmdtest.LockedBuffer{}), client.JS(), listenerCopiedBuckets(false), missing)
	if code, body := get(); code != http.StatusOK || body["status"] != "degraded" || !strings.Contains(body["error"].(string), bus.SessionBucket) {
		t.Fatalf("/healthz with the session bucket missing and every other check passing = %d %v, want 200 degraded naming %s", code, body, bus.SessionBucket)
	}

	if err := client.JS().DeleteConsumer(bus.Stream, rig.consumer); err != nil {
		t.Fatalf("delete the durable consumer: %v", err)
	}
	if code, body := get(); code != http.StatusServiceUnavailable || !strings.Contains(body["error"].(string), "durable consumer") {
		t.Fatalf("/healthz with the session bucket missing and the durable deleted = %d %v, want 503 for the durable consumer", code, body)
	}
}

func TestAMissingBucketFindingNamesTheDeploymentsRepair(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]string{
		"":        "run as a listener's NATS user (NATS_NKEY_SEED_FILE), or without --inbox-prefix as the bucket operator, by the runbook at packages/envoy/infra/README.md#envoy-infra-buckets",
		"create":  "make it with plain `envoy-infra buckets create`, by the runbook at packages/envoy/infra/README.md#envoy-infra-buckets",
		"restore": "follow Recovery of the hub in the hub's manual, packages/envoy/infra/docs/nats-hub.md#recovery-of-the-hub",
	} {
		t.Run("repair "+value, func(t *testing.T) {
			t.Parallel()
			repair, err := bus.ParseCopiedBucketRepair(value)
			if err != nil {
				t.Fatalf("parse %q: %v", value, err)
			}
			missing := &missingBuckets{repair: repair}
			missing.observe(bucketReads{missing: []string{bus.RoleClaimBucket, bus.KnownSessionBucket}})

			var starting atomic.Pointer[listenerDeps]
			recorder := httptest.NewRecorder()
			healthzHandler(&starting, missing, nil, nil).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
			var waiting struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &waiting); err != nil {
				t.Fatalf("read /healthz %q: %v", recorder.Body.String(), err)
			}
			findings := map[string]string{
				"/healthz of a start":            waiting.Error,
				"/healthz of a running listener": missingBucketHealth(missing.finding([]string{bus.RoleClaimBucket})).body.Error,
			}

			logs := &cmdtest.LockedBuffer{}
			missing.report(logging.NewWithWriter("test-machine", logs))
			for line := range strings.Lines(logs.String()) {
				var entry struct{ Level, Bucket, Action string }
				if err := json.Unmarshal([]byte(line), &entry); err != nil {
					t.Fatalf("read the log line %q: %v", line, err)
				}
				findings["the "+entry.Level+" of "+entry.Bucket] = entry.Action
			}
			if len(findings) != 4 {
				t.Fatalf("the findings are %v, want both answers of /healthz and one log line for each of the two buckets", findings)
			}
			for where, finding := range findings {
				if !strings.Contains(finding, want) {
					t.Errorf("%s names the repair %q, want %q", where, finding, want)
				}
			}
		})
	}
}

type pingStreamGone struct{ kvCache }

func (pingStreamGone) WatchErr() error { return nil }
func (pingStreamGone) Ping() error     { return natsgo.ErrStreamNotFound }

func TestHealthzNamesOnlyTheBucketsAReadFindsMissing(t *testing.T) {
	client := setupTestNATS(t)
	rig := startReceiverRigOnHeldLeaseClock(t, client.Conn.ConnectedUrl(), "healthz-names-the-missing-bucket", "pod-a",
		func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() }, testReceiveTiming(), testLeaseTiming())
	rig.awaitState(t, receiveActive, 10*time.Second)
	subscribeRoleLane(t, client)
	if err := bustest.ProvisionOn(t, client.Conn, 1); err != nil {
		t.Fatalf("provision: %v", err)
	}
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	if err := sessions.WaitForCacheReady(t.Context()); err != nil {
		t.Fatalf("wait for the session copy: %v", err)
	}
	if err := client.JS().DeleteKeyValue(bus.RoleClaimBucket); err != nil {
		t.Fatalf("delete the role bucket: %v", err)
	}
	if _, err := client.JS().StreamInfo("KV_" + bus.InterestBucket); err != nil {
		t.Fatalf("control: the interest bucket is not there to be named wrongly: %v", err)
	}
	missing := &missingBuckets{}
	var state atomic.Pointer[listenerDeps]
	state.Store(&listenerDeps{client: client, roleLane: client, receiver: rig.receiver, sessions: sessions, caches: []listenerCache{
		{name: "interest", cache: pingStreamGone{}, buckets: []string{bus.InterestBucket, bus.RoleClaimBucket}, missing: missing},
	}})
	recorder := httptest.NewRecorder()
	healthzHandler(&state, missing, nil, nil).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var body struct {
		Status  string   `json:"status"`
		Missing []string `json:"missing_buckets"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("read /healthz %q: %v", recorder.Body.String(), err)
	}
	if recorder.Code != http.StatusOK || body.Status != "degraded" || !slices.Equal(body.Missing, []string{bus.RoleClaimBucket}) {
		t.Fatalf("/healthz with only %s deleted = %d %s, want 200 degraded naming [%s] alone", bus.RoleClaimBucket, recorder.Code, recorder.Body.String(), bus.RoleClaimBucket)
	}
}

type watchEnded struct {
	kvCache
	err error
}

func (c watchEnded) WatchErr() error { return c.err }
func (c watchEnded) Ping() error     { return c.err }

func TestAWatcherEndedByADeletedBucketIsAnsweredAsTheMissingBucket(t *testing.T) {
	client := setupTestNATS(t)
	rig := startReceiverRigOnHeldLeaseClock(t, client.Conn.ConnectedUrl(), "healthz-watcher-ended", "pod-a",
		func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() }, testReceiveTiming(), testLeaseTiming())
	rig.awaitState(t, receiveActive, 10*time.Second)
	subscribeRoleLane(t, client)
	if err := bustest.ProvisionOn(t, client.Conn, 1); err != nil {
		t.Fatalf("provision: %v", err)
	}
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	if err := sessions.WaitForCacheReady(t.Context()); err != nil {
		t.Fatalf("wait for the session copy: %v", err)
	}
	if err := client.JS().DeleteKeyValue(bus.SessionBucket); err != nil {
		t.Fatalf("delete the session bucket: %v", err)
	}
	ended := errors.New("session KV bucket was deleted under its watcher")
	answer := func(bucket string) (int, string, []string) {
		missing := &missingBuckets{}
		var state atomic.Pointer[listenerDeps]
		state.Store(&listenerDeps{client: client, roleLane: client, receiver: rig.receiver, sessions: sessions, caches: []listenerCache{
			{name: "session", cache: watchEnded{err: ended}, buckets: []string{bucket}, missing: missing},
		}})
		recorder := httptest.NewRecorder()
		healthzHandler(&state, missing, nil, nil).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		var body struct {
			Status  string   `json:"status"`
			Error   string   `json:"error"`
			Missing []string `json:"missing_buckets"`
		}
		_ = json.Unmarshal(recorder.Body.Bytes(), &body)
		if body.Status == "unhealthy" {
			return recorder.Code, body.Error, body.Missing
		}
		return recorder.Code, body.Status, body.Missing
	}
	if code, status, missing := answer(bus.SessionBucket); code != http.StatusOK || status != "degraded" || !slices.Equal(missing, []string{bus.SessionBucket}) {
		t.Fatalf("/healthz over a watcher its deleted bucket ended = %d %q %v, want 200 degraded naming [%s]", code, status, missing, bus.SessionBucket)
	}
	if code, reported, _ := answer(bus.InterestBucket); code != http.StatusServiceUnavailable || !strings.Contains(reported, "KV watcher") {
		t.Fatalf("/healthz over a watcher that ended with its bucket still there = %d %q, want 503 naming the KV watcher", code, reported)
	}
}
