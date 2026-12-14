package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

// /healthz's issuer fields name each configured issuer's discovery and leave the answer they are
// added to as it was: a pair that is not configured is null, a configured one is false until its
// issuer is read, and the status code and every other field are the answer's own, a 503 included,
// so the fields never decide the status. The test reads five answers, each as writeHealth writes
// it: the handler's starting (503 until the listener is ready), waiting (a copied bucket missing
// at the start) and degraded (a bucket deleted while it runs) answers, a dependency's unhealthy
// one (dependencyHealth), and a dependency's degraded one with extra fields
// (dependencyHealthWith), as the cutover marker's stall answer carries.
func TestTheHealthzIssuerFieldsNeverDecideTheAnswer(t *testing.T) {
	// Not parallel: its test lease lapses if one renewal is 300 ms late.
	auth := listenerAPIAuth{verifier: oidc.NewLazyVerifier("http://127.0.0.1:1", listenerTestAudience)}
	issuers := func(health *listenerwire.Health) { issuerHealthFields(auth, health) }
	var starting atomic.Pointer[listenerDeps]
	waiting := &missingBuckets{}
	waiting.observe(bucketReads{missing: []string{bus.InterestBucket}})
	waitingError, err := json.Marshal((&bucketsMissingError{buckets: []string{bus.InterestBucket}}).Error() + "; the listener's start waits for it and serves no route until it exists")
	if err != nil {
		t.Fatal(err)
	}
	// The server answers, the durable is bound, and the self-health monitor's read found the
	// deleted role bucket missing, so /healthz answers 200 "degraded".
	client := setupTestNATS(t)
	rig := startReceiverRig(t, client.Conn.ConnectedUrl(), "healthz-issuers-with-a-bucket-missing", "pod-a",
		func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() }, testReceiveTiming(), testLeaseTiming())
	rig.awaitState(t, receiveActive, 10*time.Second)
	subscribeRoleLane(t, client)
	if err := bustest.Provision(client.Conn, 1); err != nil {
		t.Fatalf("provision: %v", err)
	}
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	if err := client.JS().DeleteKeyValue(bus.RoleClaimBucket); err != nil {
		t.Fatalf("delete the role bucket: %v", err)
	}
	gone := &missingBuckets{}
	gone.observe(readBuckets(t.Context(), client.JS(), []string{bus.RoleClaimBucket}))
	if !gone.holdsAnyOf([]string{bus.RoleClaimBucket}) {
		t.Fatalf("control: a read of the deleted role bucket did not find it missing")
	}
	var running atomic.Pointer[listenerDeps]
	running.Store(&listenerDeps{client: client, roleLane: client, receiver: rig.receiver, sessions: sessions, caches: []listenerCache{
		{name: "role claim", cache: pingStreamGone{}, buckets: []string{bus.RoleClaimBucket}, missing: gone},
	}})
	degradedError, err := json.Marshal((&bucketsMissingError{buckets: []string{bus.RoleClaimBucket}}).Error())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		answer func(w http.ResponseWriter)
		status int
		fields map[string]string
	}{
		{
			name: "the starting answer",
			answer: func(w http.ResponseWriter) {
				healthzHandler(&starting, nil, nil, issuers).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
			},
			status: http.StatusServiceUnavailable,
			fields: map[string]string{"status": `"starting"`},
		},
		{
			name: "the waiting answer",
			answer: func(w http.ResponseWriter) {
				healthzHandler(&starting, waiting, nil, issuers).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
			},
			status: http.StatusServiceUnavailable,
			fields: map[string]string{"status": `"waiting"`, "error": string(waitingError), "missing_buckets": `["` + bus.InterestBucket + `"]`},
		},
		{
			name: "the degraded answer for a missing bucket",
			answer: func(w http.ResponseWriter) {
				healthzHandler(&running, gone, nil, issuers).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
			},
			status: http.StatusOK,
			fields: map[string]string{"status": `"degraded"`, "error": string(degradedError), "missing_buckets": `["` + bus.RoleClaimBucket + `"]`},
		},
		{
			name: "an unhealthy dependency",
			answer: func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "application/json")
				writeHealth(w, dependencyHealth("session kv", errors.New("probe failed"), true), issuers)
			},
			status: http.StatusServiceUnavailable,
			fields: map[string]string{"status": `"unhealthy"`, "error": `"session kv unavailable: probe failed"`},
		},
		{
			name: "a degraded dependency with extra fields",
			answer: func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "application/json")
				writeHealth(w, dependencyHealthWith("cutover marker read", errors.New("read failed"), false,
					listenerwire.Health{Bucket: "envoy_sessions", Key: "envoy.bucket"}), issuers)
			},
			status: http.StatusOK,
			fields: map[string]string{"status": `"degraded"`, "error": `"cutover marker read unavailable: read failed"`,
				"bucket": `"envoy_sessions"`, "key": `"envoy.bucket"`},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c.answer(recorder)
			if recorder.Code != c.status || recorder.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("/healthz with the issuer fields = %d (%q), want %d and the JSON type", recorder.Code, recorder.Header().Get("Content-Type"), c.status)
			}
			var body map[string]json.RawMessage
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatalf("/healthz answered %q: %v", recorder.Body, err)
			}
			want := map[string]string{"oidc": `false`, "google": `null`}
			for field, value := range c.fields {
				want[field] = value
			}
			if len(body) != len(want) {
				t.Errorf("/healthz answered %d fields, want %d: %s", len(body), len(want), recorder.Body)
			}
			for field, value := range want {
				if got := string(body[field]); got != value {
					t.Errorf("/healthz %q = %s, want %s (answer %s)", field, got, value, recorder.Body)
				}
			}
		})
	}
}
