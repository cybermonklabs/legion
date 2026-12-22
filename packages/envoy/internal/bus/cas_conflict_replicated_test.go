//go:build odatrace

package bus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// replicatedConflict is the code a write that loses to a write of its key still being replicated
// carries on a stream of more than one copy (testnats.Cluster.HoldRace). The rows below
// check it first: a write that met the 10071 a stream of one copy answers, which nats.ErrKeyExists
// matches by code, proves nothing about a replicated bucket.
var replicatedConflict = &nats.APIError{ErrorCode: nats.JSErrCodeStreamWrongLastSequenceConstant}

// Each conditional write of a bucket of three copies that loses to a write of its key still being
// replicated is answered 10164, not the 10071 a bucket of one copy answers, and IsCASConflict counts
// it a conflict all the same: a Create of the key, an Update at its revision, and a Delete and a
// Purge at its revision (nats.LastRevision). nats.ErrKeyExists matches 10071 alone, so it misses the
// Delete and the Purge, which nats.go v1.55.0 names nats.ErrKeyRevisionMismatch; nats.go wraps a
// Create's 10164 in nats.ErrKeyExists itself, and this package's Update wraps its own (Update).
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds each race's rewrite at every member's store of it (testnats.Cluster.HoldRace).
func TestForcedOrderAConditionalWriteThatLosesToAReplicatingWriteIsACASConflict(t *testing.T) {
	cluster := testnats.StartClusterOnMemoryFilesystem(t, 3)
	hooks := testnats.Hook(t)
	conn, js := memberJetStream(t, cluster, 0)
	const bucket = "envoy_replicated_conflict_test"
	opened, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3, History: 5})
	if err != nil {
		t.Fatalf("create the three-copy bucket: %v", err)
	}
	// A Create that lost reads the key back to tell a deleted key from one that is there, and that
	// read can go to any copy. The race holds no route (testnats.HeldRace), so the read is answered
	// as any read is, and waits as any read does.
	rowJS, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	legacy, err := rowJS.KeyValue(bucket)
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	kv := NewKeyValue(legacy, opened.WatchHandle(), opened.Streams())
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
			// The fixture put goes through the bucket's own jetstream handle, sent until a stream
			// takes it (testnats.PutFixture), and not through kv: sent once around a change of the
			// bucket's leader, as an election on a loaded machine is, a put can draw no answer at all.
			revision := testnats.PutFixture(t, row.key, opened.WatchHandle(), row.key, []byte("v"))
			err := cluster.HoldRace(t, hooks, "KV_"+bucket, "$KV."+bucket+"."+row.key).Lose(t, 1, func() error {
				return row.write(row.key, revision)
			})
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
//
// Only the write at the marker's revision must lose the race, so the hold stands for it alone: the
// Create goes through a proxy to member 0 that keeps that write back (testnats.Proxy.Withhold)
// until the hold stands.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds the race's rewrite at every member's store of it (testnats.Cluster.HoldRace).
func TestForcedOrderACreateOverADeleteMarkerThatLosesToAReplicatingWriteIsACASConflict(t *testing.T) {
	cluster := testnats.StartClusterOnMemoryFilesystem(t, 3)
	hooks := testnats.Hook(t)
	conn, js := memberJetStream(t, cluster, 0)
	const bucket = "envoy_replicated_marker_test"
	opened, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3, History: 5})
	if err != nil {
		t.Fatalf("create the three-copy bucket: %v", err)
	}
	proxy := testnats.StartProxy(t, cluster.Servers[0].URL())
	proxied := testnats.Connect(t, proxy.URL())
	t.Cleanup(proxied.Close)
	// No span of its own: an answer can come late on a loaded machine with nothing wrong.
	bucketJS, err := proxied.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream for the bucket: %v", err)
	}
	legacy, err := bucketJS.KeyValue(bucket)
	if err != nil {
		t.Fatalf("open the bucket through the proxy: %v", err)
	}
	kv := NewKeyValue(legacy, opened.WatchHandle(), opened.Streams())
	// The key's record and its delete marker are fixture writes, each sent until a stream takes it
	// (testnats.AwaitWrite): sent once around a change of the bucket's leader, as an election on a
	// loaded machine is, with a wait of the test's give-up, one that draws no answer would hold the
	// row there. A delete sent again writes another delete marker, and the key stays deleted.
	testnats.PutFixture(t, "the key", opened.WatchHandle(), "marked", []byte("v"))
	if err := testnats.AwaitWrite(t, "the delete of the key", func(ctx context.Context) error {
		return opened.WatchHandle().Delete(ctx, "marked")
	}); err != nil {
		t.Fatalf("delete the key: %v", err)
	}
	cluster.AwaitReplicated(t, "KV_"+bucket)

	subject := "$KV." + bucket + ".marked"
	marker, err := bucketJS.GetLastMsg("KV_"+bucket, subject)
	if err != nil {
		t.Fatalf("read the key's delete marker: %v", err)
	}
	again := proxy.Withhold(subject, fmt.Sprintf("%s: %d\r\n", nats.ExpectedLastSubjSeqHdr, marker.Sequence))
	created := make(chan error, 1)
	go func() {
		_, err := kv.Create("marked", []byte("x"))
		created <- err
	}()
	testwait.Receive(t, "the Create's write at the delete marker's revision to reach the proxy", again.Held())
	err = cluster.HoldRace(t, hooks, "KV_"+bucket, subject).Lose(t, 1, func() error {
		again.Release()
		return <-created
	})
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
	last, err := rowJetStream(t, conn).GetLastMsg("KV_"+bucket, "$KV."+bucket+".marked")
	if err != nil {
		t.Fatalf("read the key's last record: %v", err)
	}
	if op := last.Header.Get("KV-Operation"); op != "DEL" {
		t.Fatalf("the key's last record (revision %d) has KV-Operation %q, want DEL, a delete marker", last.Sequence, op)
	}
}

// A cursor write over a sequence that loses to a write of its subject still being replicated, on a
// stream of three copies, is ErrCursorMoved: the leader answers it 10164, not the 10071 a stream of
// one copy answers, and a lost cursor is a lost cursor whichever it answers. Only 10071 was
// ErrCursorMoved, so a kept role drain that lost its cursor to another listener's write on a
// replicated stream read the loss as a failed write.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds the race's rewrite at every member's store of it (testnats.Cluster.HoldRace).
func TestForcedOrderACursorWriteThatLosesToAReplicatingWriteIsCursorMoved(t *testing.T) {
	cluster := testnats.StartClusterOnMemoryFilesystem(t, 3)
	hooks := testnats.Hook(t)
	client, err := ConnectOwningStream([]string{cluster.Servers[0].URL()}, answered(t, WithReplicas(3), acknowledgementsUntilTheGiveUp(t))...)
	if err != nil {
		t.Fatalf("start on member %s: %v", cluster.Name(0), err)
	}
	t.Cleanup(client.Close)
	// No span of its own: an answer can come late on a loaded machine with nothing wrong.
	ctx := testwait.Context(t)
	subject := KeptRoleCursorSubject("replicated-cursor")
	data := []byte(`{"kept":1}`)
	first := firstWrite(t, client, "the first cursor write", subject, data, func(ctx context.Context) (uint64, error) {
		return client.PublishCursorAt(ctx, subject, data, 0)
	}, ErrCursorMoved)

	err = cluster.HoldRace(t, hooks, Stream, subject).Lose(t, 1, func() error {
		_, err := client.PublishCursorAt(ctx, subject, []byte(`{"kept":2}`), first)
		return err
	})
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
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds the race's rewrite at every member's store of it (testnats.Cluster.HoldRace).
func TestForcedOrderATakeoverRecordWriteThatLosesToAReplicatingWriteIsMoved(t *testing.T) {
	cluster := testnats.StartClusterOnMemoryFilesystem(t, 3)
	hooks := testnats.Hook(t)
	client, err := ConnectOwningStream([]string{cluster.Servers[0].URL()}, answered(t, WithReplicas(3), acknowledgementsUntilTheGiveUp(t))...)
	if err != nil {
		t.Fatalf("start on member %s: %v", cluster.Name(0), err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	subject := TakeoverSubject("replicated-takeover", "ses_previous", "attempt")
	record := TakeoverRecord{Role: "replicated-takeover", Previous: "ses_previous", ClaimedAt: 1}
	body, err := takeoverBody(subject, record)
	if err != nil {
		t.Fatalf("encode the first takeover record: %v", err)
	}
	first := firstWrite(t, client, "the first takeover record write", subject, body, func(ctx context.Context) (uint64, error) {
		return client.WriteTakeoverRecordAt(ctx, StoredTakeoverRecord{Subject: subject}, record)
	}, ErrTakeoverRecordMoved)

	read := StoredTakeoverRecord{Subject: subject, Sequence: first, Record: record}
	record.Next = 2
	err = cluster.HoldRace(t, hooks, Stream, subject).Lose(t, 1, func() error {
		_, err := client.WriteTakeoverRecordAt(ctx, read, record)
		return err
	})
	if !errors.Is(err, replicatedConflict) {
		t.Fatalf("the takeover record write = %v, want the replicated stream's wrong last sequence, 10164", err)
	}
	if !errors.Is(err, ErrTakeoverRecordMoved) {
		t.Fatalf("the takeover record write = %v, want an error wrapping ErrTakeoverRecordMoved", err)
	}
}

// firstWrite sends write, a fixture's write of data on subject while the subject holds no message,
// until a stream takes it (testnats.AwaitWrite), and returns the sequence it stored. These rows
// send it just after the stream is made, and around a change of the stream's leader, as an
// election on a loaded machine is, a write can draw no answer at all. A send again after a first
// that landed unanswered finds the subject holding that first write, or still writing it, and is
// refused as moved (moved): the newest message on subject is then read back until a read answers,
// within the send's wait. A message that holds data is the write this sent, and its sequence is
// returned; any other message leaves the refusal standing.
// A read-back that answered nothing by the send's end ends the send as one with no answer, which
// AwaitWrite sends again.
func firstWrite(t *testing.T, client *Client, what, subject string, data []byte, write func(context.Context) (uint64, error), moved error) uint64 {
	t.Helper()
	var sequence uint64
	if err := testnats.AwaitWrite(t, what, func(ctx context.Context) error {
		stored, err := write(ctx)
		if !errors.Is(err, moved) {
			sequence = stored
			return err
		}
		for {
			last, readErr := client.LastStoredMessage(ctx, subject)
			if readErr == nil {
				if !bytes.Equal(last.Data, data) {
					return err
				}
				sequence = last.Sequence
				return nil
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("%w: the send was refused as moved (%w), and no read-back of the subject answered: %w", ctx.Err(), err, readErr)
			case <-time.After(testwait.Poll):
			}
		}
	}); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return sequence
}
