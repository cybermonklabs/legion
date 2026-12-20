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

// A conditional write that lost to a write of its key still being replicated, on a bucket of three
// copies, is the store's own answer, as one that lost to a write already stored is: the bucket
// answers it 10164, which nats.ErrKeyExists does not match, where a bucket of one copy answers
// 10071, which it does. Before, a claim or a delete that lost such a race and reached a write
// route's error was answered as a bus that did not answer, a 503 with Retry-After: 1.
func TestALostConditionalWriteOnAReplicatedBucketIsTheStoresAnswer(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.Servers[0].URL())
	t.Cleanup(conn.Close)
	// The start's context waits the ten seconds every production caller opens its context with
	// (bus.RequestTimeout), a bound of one send, and serves EnsureKeyValue alone: on the
	// three-member cluster the start sends again its lookup, its create and its reads of the
	// bucket's stream when the members leave one unanswered (sentAgain, awaitStream), which never
	// draws an answer later, so a send that waited for the test's deadline would hold the start
	// that long.
	js, err := conn.JetStream(nats.MaxWait(bus.RequestTimeout))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	const bucket = "envoy_listener_replicated_conflict_test"
	opened, err := bus.EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3})
	if err != nil {
		t.Fatalf("create the three-copy bucket: %v", err)
	}
	// The test's own put and the race's update are each sent once, so they go through the bucket
	// opened again on a context that waits to the test's deadline, on the same connection to
	// member 0.
	bucketJS, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream for the bucket: %v", err)
	}
	legacy, err := bucketJS.KeyValue(bucket)
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	kv := bus.NewKeyValue(legacy, opened.WatchHandle(), opened.Streams())
	cluster.MoveStreamLeader(t, "KV_"+bucket, 0)
	// A fixture put, sent until a stream takes it (testnats.PutFixture): the move just above is a
	// change of the bucket's leader, around which a put can draw no answer at all.
	revision := testnats.PutFixture(t, "the record", kv.WatchHandle(), "role", []byte("claim"))
	race := cluster.RaceKeyValue(t, kv.Legacy(), 1)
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
