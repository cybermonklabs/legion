//go:build odatrace

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds the race's rewrite at every member's store of it (testnats.Cluster.RaceKeyValue).
func TestForcedOrderALostConditionalWriteOnAReplicatedBucketIsTheStoresAnswer(t *testing.T) {
	cluster := testnats.StartClusterOnMemoryFilesystem(t, 3)
	hooks := testnats.Hook(t)
	conn := testnats.Connect(t, cluster.Servers[0].URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(nats.MaxWait(bus.RequestTimeout))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	const bucket = "envoy_listener_replicated_conflict_test"
	opened, err := bus.EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3})
	if err != nil {
		t.Fatalf("create the three-copy bucket: %v", err)
	}
	bucketJS, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream for the bucket: %v", err)
	}
	legacy, err := bucketJS.KeyValue(bucket)
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	kv := bus.NewKeyValue(legacy, opened.WatchHandle(), opened.Streams())
	revision := testnats.PutFixture(t, "the record", kv.WatchHandle(), "role", []byte("claim"))
	race := cluster.RaceKeyValue(t, hooks, kv.Legacy(), 1)
	_, lost := race.Update("role", []byte("another claim"), revision)
	if race.Lost() != 1 {
		t.Fatalf("%d writes lost the race, want 1", race.Lost())
	}

	err = fmt.Errorf("write role role's claim: %w", lost)
	if !storeAnswered(context.Background(), err) {
		t.Fatalf("storeAnswered(%q) = false, want the store's answer", err)
	}
	recorder := httptest.NewRecorder()
	writeStoreError(context.Background(), recorder, err, http.StatusInternalServerError)
	if code, retry := recorder.Code, recorder.Header().Get("Retry-After"); code != http.StatusInternalServerError || retry != "" {
		t.Fatalf("the store's answer %q was answered %d with Retry-After %q, want the route's own 500", err, code, retry)
	}
}
