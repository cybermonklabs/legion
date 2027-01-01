package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestABucketDeletedBetweenTheStartsWaitAndItsOpenHoldsTheStart(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	config, _ := bus.CopiedBucketConfig(bus.SessionBucket, 1)
	if _, err := js.CreateKeyValue(&config); err != nil {
		t.Fatalf("create the session bucket: %v", err)
	}
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter("test-machine", logs)
	missing := &missingBuckets{}
	wait := func() error {
		return awaitCopiedBuckets(context.Background(), logger, func() natsgo.JetStreamContext { return js }, []string{bus.SessionBucket}, missing)
	}
	if err := wait(); err != nil {
		t.Fatalf("the start's wait with the bucket there: %v", err)
	}

	if err := js.DeleteKeyValue(bus.SessionBucket); err != nil {
		t.Fatalf("delete the session bucket: %v", err)
	}
	type opened struct {
		sessions *session.SessionRegistry
		err      error
	}
	done := make(chan opened, 1)
	go func() {
		sessions, err := openExisting(wait, func() (*session.SessionRegistry, error) {
			return session.OpenSessionRegistry(t.Context(), conn, session.WithSessionReplicas(1))
		})
		done <- opened{sessions, err}
	}()

	testwait.Until(t, "the wait to name the deleted bucket", func() ([]string, bool) {
		select {
		case got := <-done:
			if got.sessions != nil {
				t.Cleanup(got.sessions.StopWatch)
			}
			t.Fatalf("the store's open returned (%v) with its bucket deleted after the start's wait, want it waiting for the bucket", got.err)
		default:
		}
		names := missing.list()
		return names, slices.Equal(names, []string{bus.SessionBucket})
	})
	var deps atomic.Pointer[listenerDeps]
	recorder := httptest.NewRecorder()
	healthzHandler(&deps, missing, nil, nil).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var health struct {
		Status  string   `json:"status"`
		Missing []string `json:"missing_buckets"`
	}
	_ = json.Unmarshal(recorder.Body.Bytes(), &health)
	if recorder.Code != http.StatusServiceUnavailable || health.Status != "waiting" || !slices.Equal(health.Missing, []string{bus.SessionBucket}) {
		t.Fatalf("/healthz while the open waits = %d %s, want 503 waiting naming %s: the listener serves no route until the bucket exists", recorder.Code, recorder.Body.String(), bus.SessionBucket)
	}
	select {
	case got := <-done:
		if got.sessions != nil {
			t.Cleanup(got.sessions.StopWatch)
		}
		t.Fatalf("the store's open returned (%v) while its bucket is missing, want it waiting", got.err)
	case <-time.After(3 * bucketWaitInterval):
	}
	requireBucketMissing(t, js, bus.SessionBucket, "while the open waits")
	if !strings.Contains(logs.String(), missingBucketLine) {
		t.Fatalf("the wait never logged %q:\n%s", missingBucketLine, logs.String())
	}

	if _, err := js.CreateKeyValue(&config); err != nil {
		t.Fatalf("create the session bucket again: %v", err)
	}
	got := testwait.Receive(t, "the store's open to complete once the bucket was back", done)
	if got.err != nil {
		t.Fatalf("the store's open once the bucket is back: %v", got.err)
	}
	t.Cleanup(got.sessions.StopWatch)
	if err := got.sessions.Put("ses_after_wait", session.SessionEntry{MachineID: "test-machine", Title: "after the wait"}); err != nil {
		t.Fatalf("register through the opened store: %v", err)
	}
	if names := missing.list(); len(names) != 0 {
		t.Fatalf("missing after the open = %v, want none", names)
	}
}
