package bus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/nats-io/nats.go"
)

var replicatedConflict = &nats.APIError{ErrorCode: nats.JSErrCodeStreamWrongLastSequenceConstant}

func TestAConditionalWriteThatLosesToAReplicatingWriteIsACASConflict(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	const bucket = "envoy_replicated_conflict_test"
	kv, err := EnsureKeyValue(t.Context(), conn, deadlineHandles(t, conn, js), &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3, History: 5})
	if err != nil {
		t.Fatalf("create the three-copy bucket: %v", err)
	}
	cluster.MoveStreamLeader(t, "KV_"+bucket, 0)
	shortJS, err := conn.JetStream(nats.MaxWait(500 * time.Millisecond))
	if err != nil {
		t.Fatalf("open JetStream with a short wait: %v", err)
	}
	shortLegacy := testwait.Until(t, "an open of the bucket with a short wait to be answered", func() (nats.KeyValue, bool) {
		handle, err := shortJS.KeyValue(bucket)
		if err != nil && !unanswered(err) {
			t.Fatalf("open the bucket with a short wait: %v", err)
		}
		return handle, err == nil
	})
	short := NewKeyValue(shortLegacy, kv.WatchHandle(), kv.Streams())
	for _, row := range []struct {
		name      string
		key       string
		write     func(key string, revision uint64) error
		keyExists bool
	}{
		{"a create of the key", "create", func(key string, _ uint64) error {
			_, err := short.Create(key, []byte("x"))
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
			revision := testnats.PutFixture(t, row.key, kv.WatchHandle(), row.key, []byte("v"))
			release := cluster.HoldReplicatingWrite(t, "KV_"+bucket, "$KV."+bucket+"."+row.key)
			err := row.write(row.key, revision)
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

// wraps it, so the leader's 10164 is caught by IsCASConflict's code alone. The delivery
// ledger's Attempt takes this path after Clear leaves a delete marker. Interest writes and
// role claims instead update at the revision of the entry they read, including a marker
// (putInterestAt, readRoleRecordFromLeader); nats.go names that lost race ErrKeyRevisionMismatch.
func TestACreateOverADeleteMarkerThatLosesToAReplicatingWriteIsACASConflict(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	const bucket = "envoy_replicated_marker_test"
	opened, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3, History: 5})
	if err != nil {
		t.Fatalf("create the three-copy bucket: %v", err)
	}
	bucketJS, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream for the bucket: %v", err)
	}
	info, err := bucketJS.StreamInfo("KV_" + bucket)
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	undirected := info.Config
	undirected.AllowDirect = false
	testnats.UpdateStream(t, bucketJS, undirected)
	cluster.MoveStreamLeader(t, "KV_"+bucket, 0)
	legacy, err := bucketJS.KeyValue(bucket)
	if err != nil {
		t.Fatalf("open the bucket with no direct gets: %v", err)
	}
	kv := NewKeyValue(legacy, opened.WatchHandle(), opened.Streams())
	testnats.PutFixture(t, "the key", opened.WatchHandle(), "marked", []byte("v"))
	if err := testnats.AwaitWrite(t, "the delete of the key", func(ctx context.Context) error {
		return opened.WatchHandle().Delete(ctx, "marked")
	}); err != nil {
		t.Fatalf("delete the key: %v", err)
	}
	cluster.AwaitReplicated(t, "KV_"+bucket)

	release := cluster.HoldReplicatingWrite(t, "KV_"+bucket, "$KV."+bucket+".marked")
	_, err = kv.Create("marked", []byte("x"))
	release()
	if !errors.Is(err, replicatedConflict) {
		t.Fatalf("the create = %v, want the replicated stream's wrong last sequence, 10164", err)
	}
	if errors.Is(err, nats.ErrKeyExists) || errors.Is(err, nats.ErrKeyRevisionMismatch) {
		t.Fatalf("the create = %v, want the raw answer of the write over the delete marker, not one nats.go named", err)
	}
	if !IsCASConflict(err) {
		t.Fatalf("IsCASConflict(%v) = false, want a conflict", err)
	}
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

func TestIsCASConflictAnswersNoOtherError(t *testing.T) {
	t.Parallel()
	for _, err := range []error{nil, nats.ErrKeyNotFound, nats.ErrStreamNotFound, nats.ErrTimeout, errors.New("nats: no responders available for request")} {
		if IsCASConflict(err) {
			t.Errorf("IsCASConflict(%v) = true, want false", err)
		}
	}
}

func TestACursorWriteThatLosesToAReplicatingWriteIsCursorMoved(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	client, err := ConnectOwningStream([]string{cluster.Servers[0].URL()}, WithReplicas(3))
	if err != nil {
		t.Fatalf("start on member %s: %v", cluster.Name(0), err)
	}
	t.Cleanup(client.Close)
	cluster.MoveStreamLeader(t, Stream, 0)
	ctx := testwait.Context(t)
	subject := KeptRoleCursorSubject("replicated-cursor")
	data := []byte(`{"kept":1}`)
	first := firstWrite(t, client, "the first cursor write", subject, data, func(ctx context.Context) (uint64, error) {
		return client.PublishCursorAt(ctx, subject, data, 0)
	}, ErrCursorMoved)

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

//nolint:paralleltest // routes frozen past the 4 s election timeout let a follower campaign.
func TestATakeoverRecordWriteThatLosesToAReplicatingWriteIsMoved(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	client, err := ConnectOwningStream([]string{cluster.Servers[0].URL()}, WithReplicas(3))
	if err != nil {
		t.Fatalf("start on member %s: %v", cluster.Name(0), err)
	}
	t.Cleanup(client.Close)
	cluster.MoveStreamLeader(t, Stream, 0)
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
