package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
)

func TestALostConditionalWriteOnAReplicatedBucketIsTheStoresAnswer(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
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
	cluster.MoveStreamLeader(t, "KV_"+bucket, 0)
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

func leaderReadListenerState(t *testing.T, cluster *testnats.Cluster) bus.KeyValue {
	t.Helper()
	conn := testnats.Connect(t, cluster.Servers[0].URL())
	t.Cleanup(conn.Close)
	var opened bus.KeyValue
	testwait.Until(t, "the listener state bucket to open with three copies", func() (string, bool) {
		var err error
		opened, err = openListenerState(t.Context(), conn, 3, listenerStateRequestWait)
		return fmt.Sprint(err), err == nil
	})
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stream := "KV_" + bus.ListenerStateBucket
	undirected := testnats.AwaitSettledStream(t, js, stream).Config
	undirected.AllowDirect = false
	testnats.UpdateStream(t, js, undirected)
	cluster.MoveStreamLeader(t, stream, 0)
	legacy, err := js.KeyValue(bus.ListenerStateBucket)
	if err != nil {
		t.Fatalf("open the bucket with no direct gets: %v", err)
	}
	return bus.NewKeyValue(legacy, opened.WatchHandle(), opened.Streams())
}

// A standby's take of a deleted lease record that loses to a write of the key still being
// replicated, on a bucket of three copies, is a lost race, as one that loses to a write already
// stored is. A read answers no record for a key whose last message is a delete marker, so the take
// is a Create, and nats.go's Create sends its write again at the marker's revision and returns that
// write's 10164 as it is, which nats.ErrKeyExists does not match. The standby reads the record again
// at once and notes no failure, and its next take holds the lease. It catches a standby that notes
// the lost take as a failed bucket call and waits a whole poll.
func TestALeaseTakeOverADeletedRecordThatLosesToAReplicatingWriteIsALostRace(t *testing.T) {
	// Not parallel: routes frozen past the 4 s election timeout let a follower campaign.
	cluster := testnats.StartCluster(t, 3)
	kv := leaderReadListenerState(t, cluster)
	putLease(t, kv, `{"holder":"pod-gone","boot":"0011223344556677"}`)
	if err := kv.Delete(leaseTestKey); err != nil {
		t.Fatalf("delete the lease record: %v", err)
	}
	cluster.AwaitReplicated(t, "KV_"+bus.ListenerStateBucket)
	bounded, err := kv.Conn().JetStream(nats.MaxWait(listenerStateRequestWait))
	if err != nil {
		t.Fatalf("open JetStream with the lease's call limit: %v", err)
	}
	var leased nats.KeyValue
	testwait.Until(t, "the bucket to open for the lease", func() (string, bool) {
		var err error
		leased, err = bounded.KeyValue(bus.ListenerStateBucket)
		return fmt.Sprint(err), err == nil
	})
	race := cluster.RaceKeyValue(t, leased, 1)
	var logs lockedBuffer
	a := newLease(boundedLegacyLeaseKV(kv, race), leaseTestMachine, "pod-a", productionLeaseConfig(), newFakeLeaseClock().now, logging.NewWithWriter(leaseTestMachine, &logs), nil)

	if wait := a.step(); wait != 0 {
		t.Fatalf("step after a take that lost the race waits %s, want 0: read the record again at once; the log is:\n%s", wait, logs.String())
	}
	if race.Lost() != 1 {
		t.Fatalf("%d takes lost the race, want 1", race.Lost())
	}
	if status := a.Status(); status.Holding || status.Term != 0 {
		t.Fatalf("status = %+v, want not holding, no term", status)
	}
	if a.Status().FailingReason != "" || strings.Contains(logs.String(), "listener lease state unavailable") {
		t.Fatalf("the lost take was noted as a failed bucket call; the log is:\n%s", logs.String())
	}

	if wait := a.step(); wait != leaseRenewEvery {
		t.Fatalf("step after the race was spent waits %s, want the renewal interval %s; the log is:\n%s", wait, leaseRenewEvery, logs.String())
	}
	if status := a.Status(); !status.Holding || status.Term != 1 || status.How != leaseTakenAbsent {
		t.Fatalf("status = %+v, want holding term 1 taken from an absent record", status)
	}
	if record, _ := readLease(t, kv); record.Holder != "pod-a" {
		t.Fatalf("record = %+v, want pod-a's", record.leaseFields)
	}
}
