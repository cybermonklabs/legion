package bus

import (
	"errors"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// replicatedConflict is the code a write that loses to a write of its key still being replicated
// carries on a stream of more than one copy (testnats.Cluster.HoldReplicatingWrite). The rows below
// check it first: a write that met the 10071 a stream of one copy answers, which nats.ErrKeyExists
// matches by code, proves nothing about a replicated bucket.
var replicatedConflict = &nats.APIError{ErrorCode: nats.JSErrCodeStreamWrongLastSequenceConstant}

// leadingMember uses js to wait for the stream's copies to settle and returns the member that
// leads it. The tests write through that member so writes reach the leader even when the routes
// are frozen. Moving the leader instead can leave a StreamInfo request unanswered.
func leadingMember(t *testing.T, cluster *testnats.Cluster, js nats.JetStreamContext, stream string) int {
	t.Helper()
	info := testnats.AwaitSettledStream(t, js, stream)
	leader := cluster.Member(info.Cluster.Leader)
	if leader < 0 {
		t.Fatalf("stream %s is led by %q, which is not a cluster member", stream, info.Cluster.Leader)
	}
	return leader
}

// leaderBucket disables direct gets before opening the bucket because the handle reads AllowDirect
// at open. A direct get may go to a follower that cannot answer while the routes are frozen.
// With direct gets disabled, the connected stream leader answers the read.
func leaderBucket(t *testing.T, cluster *testnats.Cluster, bucket string) (nats.JetStreamContext, KeyValue) {
	t.Helper()
	conn, js := memberJetStream(t, cluster, 0)
	if _, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3, History: 5}); err != nil {
		t.Fatalf("create the three-copy bucket: %v", err)
	}
	stream := "KV_" + bucket
	cluster.AwaitStreamApplied(t, natsserver.DEFAULT_GLOBAL_ACCOUNT, stream)
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	config := info.Config
	config.AllowDirect = false
	testnats.UpdateStream(t, js, config)
	leader := leadingMember(t, cluster, js, stream)
	conn, _ = memberJetStream(t, cluster, leader)
	bucketJS, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream for the bucket: %v", err)
	}
	kv, err := OpenKeyValue(testwait.Context(t), conn, bucketJS, bucket)
	if err != nil {
		t.Fatalf("open the bucket on the leader with no direct gets: %v", err)
	}
	return bucketJS, kv
}

// TestAWriteThatLosesToAReplicatingWriteOnAClusterOfThreeMembers shares one cluster so the rows
// wait for nats-server's metadata election only once. The rows run one after another because each
// freezes the cluster's routes until it releases its held write.
func TestAWriteThatLosesToAReplicatingWriteOnAClusterOfThreeMembers(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	cluster.AwaitStatistics(t)
	for _, row := range []struct {
		name  string
		check func(*testing.T, *testnats.Cluster)
	}{
		{"a conditional write is a CAS conflict", checkConditionalWriteLosesIsCASConflict},
		{"a create over a delete marker is a CAS conflict", checkCreateOverDeleteMarkerLosesIsCASConflict},
		{"a cursor write is ErrCursorMoved", checkCursorWriteLosesIsCursorMoved},
		{"a takeover record write is ErrTakeoverRecordMoved", checkTakeoverRecordWriteLosesIsMoved},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.check(t, cluster)
		})
	}
}

// Each conditional write of a bucket of three copies that loses to a write of its key still being
// replicated is answered 10164, not the 10071 a bucket of one copy answers, and IsCASConflict counts
// it a conflict all the same: a Create of the key, an Update at its revision, and a Delete and a
// Purge at its revision (nats.LastRevision). nats.ErrKeyExists matches 10071 alone, so it misses the
// Delete and the Purge, which nats.go v1.55.0 names nats.ErrKeyRevisionMismatch; nats.go wraps a
// Create's 10164 in nats.ErrKeyExists itself, and this package's Update wraps its own (Update).
func checkConditionalWriteLosesIsCASConflict(t *testing.T, cluster *testnats.Cluster) {
	const bucket = "envoy_replicated_conflict_test"
	_, kv := leaderBucket(t, cluster, bucket)
	for _, row := range []struct {
		name  string
		key   string
		write func(key string, revision uint64) error
		// keyExists is what errors.Is(err, nats.ErrKeyExists) answers of the write's error.
		keyExists bool
	}{
		{"a create of the key", "create", func(key string, _ uint64) error {
			_, err := kv.Create(key, []byte("x"))
			return err
		}, true},
		{"an update at the key's revision", "update", func(key string, revision uint64) error {
			_, err := kv.Update(key, []byte("x"), revision)
			return err
		}, true},
		{"a delete at the key's revision", "delete", func(key string, revision uint64) error {
			return kv.Delete(key, nats.LastRevision(revision))
		}, false},
		{"a purge at the key's revision", "purge", func(key string, revision uint64) error {
			return kv.Purge(key, nats.LastRevision(revision))
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			revision, err := kv.Put(row.key, []byte("v"))
			if err != nil {
				t.Fatalf("put %s: %v", row.key, err)
			}
			release := cluster.HoldReplicatingWrite(t, "KV_"+bucket, "$KV."+bucket+"."+row.key)
			err = row.write(row.key, revision)
			release()
			if !errors.Is(err, replicatedConflict) {
				t.Fatalf("the write = %v, want the replicated stream's wrong last sequence, 10164", err)
			}
			if !IsCASConflict(err) {
				t.Fatalf("IsCASConflict(%v) = false, want a conflict", err)
			}
			if got := errors.Is(err, nats.ErrKeyExists); got != row.keyExists {
				t.Fatalf("errors.Is(%v, nats.ErrKeyExists) = %t, want %t", err, got, row.keyExists)
			}
		})
	}
}

// A Create of a key whose last record is a delete marker that loses to a write of the key still
// being replicated, on a bucket of three copies, is a CAS conflict. nats.go v1.55.0's Create sends
// its write at revision 0, reads the key back on that write's refusal, and, finding the delete
// marker (nats.ErrKeyDeleted), sends the write again at the marker's revision and returns that
// write's error as it is (kv.go:737-738): neither nats.ErrKeyExists nor nats.ErrKeyRevisionMismatch
// wraps it, so the leader's 10164 is caught by IsCASConflict's code alone. Neither the store's
// interest write nor its role claim takes this path: each writes with an Update at the revision of
// the entry its read found, a delete marker's included (putInterestAt, roleClaimToWrite), and
// nats.go names that Update's lost race nats.ErrKeyRevisionMismatch, which IsCASConflict matches by
// class.
func checkCreateOverDeleteMarkerLosesIsCASConflict(t *testing.T, cluster *testnats.Cluster) {
	const bucket = "envoy_replicated_marker_test"
	bucketJS, kv := leaderBucket(t, cluster, bucket)
	if _, err := kv.Put("marked", []byte("v")); err != nil {
		t.Fatalf("put the key: %v", err)
	}
	if err := kv.Delete("marked"); err != nil {
		t.Fatalf("delete the key: %v", err)
	}
	cluster.AwaitReplicated(t, "KV_"+bucket)

	release := cluster.HoldReplicatingWrite(t, "KV_"+bucket, "$KV."+bucket+".marked")
	_, err := kv.Create("marked", []byte("x"))
	release()
	if !errors.Is(err, replicatedConflict) {
		t.Fatalf("the create = %v, want the replicated stream's wrong last sequence, 10164", err)
	}
	// The write again at the marker's revision is the one that answered: Create's own refusal
	// wraps nats.ErrKeyExists, and this error carries neither class.
	if errors.Is(err, nats.ErrKeyExists) || errors.Is(err, nats.ErrKeyRevisionMismatch) {
		t.Fatalf("the create = %v, want the raw answer of the write over the delete marker, not one nats.go named", err)
	}
	if !IsCASConflict(err) {
		t.Fatalf("IsCASConflict(%v) = false, want a conflict", err)
	}
	// The write the Create lost to rewrote the delete marker, so the key is still deleted: a read
	// answers no key, and the record it stands at is a delete marker.
	if entry, err := kv.Get("marked"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("read the key after the race = %v, %v; want nats.ErrKeyNotFound, the key still deleted", entry, err)
	}
	last, err := bucketJS.GetLastMsg("KV_"+bucket, "$KV."+bucket+".marked")
	if err != nil {
		t.Fatalf("read the key's last record: %v", err)
	}
	if op := last.Header.Get("KV-Operation"); op != "DEL" {
		t.Fatalf("the key's last record (revision %d) has KV-Operation %q, want DEL, a delete marker", last.Sequence, op)
	}
}

// IsCASConflict answers for nothing but a lost conditional write: no error, a key that is not
// there, a stream that is not there, and a request nobody answered are no conflicts.
func TestIsCASConflictAnswersNoOtherError(t *testing.T) {
	t.Parallel()

	for _, err := range []error{nil, nats.ErrKeyNotFound, nats.ErrStreamNotFound, nats.ErrTimeout, errors.New("nats: no responders available for request")} {
		if IsCASConflict(err) {
			t.Errorf("IsCASConflict(%v) = true, want false", err)
		}
	}
}

// A cursor write over a sequence that loses to a write of its subject still being replicated, on a
// stream of three copies, is ErrCursorMoved: the leader answers it 10164, not the 10071 a stream of
// one copy answers, and a lost cursor is a lost cursor whichever it answers. Only 10071 was
// ErrCursorMoved, so a kept role drain that lost its cursor to another listener's write on a
// replicated stream read the loss as a failed write.
func checkCursorWriteLosesIsCursorMoved(t *testing.T, cluster *testnats.Cluster) {
	// Keep the publish acknowledgement timer from ending either cursor write before the leader
	// answers: both clients take as their acknowledgement clock one fake whose moment stands still
	// (clocktest.New) and that nothing moves before the test's give-up (movedAtTheGiveUp).
	acknowledgements := movedAtTheGiveUp(t, clocktest.New(time.Now()))
	client, err := ConnectOwningStream([]string{cluster.Servers[0].URL()}, answered(t, WithReplicas(3), WithPublishAcknowledgementClock(acknowledgements))...)
	if err != nil {
		t.Fatalf("start on member %s: %v", cluster.Name(0), err)
	}
	t.Cleanup(client.Close)
	if leader := leadingMember(t, cluster, client.JS(), Stream); leader != 0 {
		client, err = ConnectOwningStream([]string{cluster.Servers[leader].URL()}, answered(t, WithReplicas(3), WithPublishAcknowledgementClock(acknowledgements))...)
		if err != nil {
			t.Fatalf("start on leader %s: %v", cluster.Name(leader), err)
		}
		t.Cleanup(client.Close)
	}
	// No span of its own: an answer can come late on a loaded machine with nothing wrong.
	ctx := testwait.Context(t)
	subject := KeptRoleCursorSubject("replicated-cursor")
	first, err := client.PublishCursorAt(ctx, subject, []byte(`{"kept":1}`), 0)
	if err != nil {
		t.Fatalf("the first cursor write: %v", err)
	}

	release := cluster.HoldReplicatingWrite(t, Stream, subject)
	_, err = client.PublishCursorAt(ctx, subject, []byte(`{"kept":2}`), first)
	release()
	if !errors.Is(err, replicatedConflict) {
		t.Fatalf("the cursor write = %v, want the replicated stream's wrong last sequence, 10164", err)
	}
	if !errors.Is(err, ErrCursorMoved) {
		t.Fatalf("the cursor write = %v, want an error wrapping ErrCursorMoved", err)
	}
}

// A takeover record write over a sequence that loses to a write of its subject still being
// replicated, on a stream of three copies, is ErrTakeoverRecordMoved: the leader answers it 10164,
// not the 10071 a stream of one copy answers, and a lost race is a lost race whichever it answers.
// The row writes through the member that leads the stream rather than moving the leader, since a
// move is a step-down and an election, and a missed election waits out nats-server's election
// timeout. Both clients take one publish acknowledgement clock (WithPublishAcknowledgementClock), a
// fake whose moment stands still (clocktest.New) and that nothing moves before the test's give-up
// (movedAtTheGiveUp), so publishBound, which each write arms on it (publishStoredRaw), cannot end
// either write before the leader answers, and the writes run under testwait.Context, which ends at
// the test's give-up.
func checkTakeoverRecordWriteLosesIsMoved(t *testing.T, cluster *testnats.Cluster) {
	acknowledgements := movedAtTheGiveUp(t, clocktest.New(time.Now()))
	client, err := ConnectOwningStream([]string{cluster.Servers[0].URL()}, answered(t, WithReplicas(3), WithPublishAcknowledgementClock(acknowledgements))...)
	if err != nil {
		t.Fatalf("start on member %s: %v", cluster.Name(0), err)
	}
	t.Cleanup(client.Close)
	if leader := leadingMember(t, cluster, client.JS(), Stream); leader != 0 {
		client, err = ConnectOwningStream([]string{cluster.Servers[leader].URL()}, answered(t, WithReplicas(3), WithPublishAcknowledgementClock(acknowledgements))...)
		if err != nil {
			t.Fatalf("start on leader %s: %v", cluster.Name(leader), err)
		}
		t.Cleanup(client.Close)
	}
	ctx := testwait.Context(t)
	subject := TakeoverSubject("replicated-takeover", "ses_previous", "attempt")
	record := TakeoverRecord{Role: "replicated-takeover", Previous: "ses_previous", ClaimedAt: 1}
	first, err := client.WriteTakeoverRecordAt(ctx, StoredTakeoverRecord{Subject: subject}, record)
	if err != nil {
		t.Fatalf("the first takeover record write: %v", err)
	}

	read := StoredTakeoverRecord{Subject: subject, Sequence: first, Record: record}
	record.Next = 2
	release := cluster.HoldReplicatingWrite(t, Stream, subject)
	_, err = client.WriteTakeoverRecordAt(ctx, read, record)
	release()
	if !errors.Is(err, replicatedConflict) {
		t.Fatalf("the takeover record write = %v, want the replicated stream's wrong last sequence, 10164", err)
	}
	if !errors.Is(err, ErrTakeoverRecordMoved) {
		t.Fatalf("the takeover record write = %v, want an error wrapping ErrTakeoverRecordMoved", err)
	}
}
