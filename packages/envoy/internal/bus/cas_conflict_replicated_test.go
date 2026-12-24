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

var replicatedConflict = &nats.APIError{ErrorCode: nats.JSErrCodeStreamWrongLastSequenceConstant}

//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds each race's rewrite at every member's store of it (testnats.Cluster.HoldRace).
func TestForcedOrderAConditionalWriteThatLosesToAReplicatingWriteIsACASConflict(t *testing.T) {
	cluster := testnats.StartClusterOnMemoryFilesystem(t, 3)
	hooks := testnats.Hook(t)
	conn, js := memberJetStream(t, cluster, 0)
	const bucket = "envoy_replicated_conflict_test"
	opened, err := EnsureKeyValue(t.Context(), conn, deadlineHandles(t, conn, js), &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3, History: 5})
	if err != nil {
		t.Fatalf("create the three-copy bucket: %v", err)
	}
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
		name      string
		key       string
		write     func(key string, revision uint64) error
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
	bucketJS, err := proxied.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream for the bucket: %v", err)
	}
	legacy, err := bucketJS.KeyValue(bucket)
	if err != nil {
		t.Fatalf("open the bucket through the proxy: %v", err)
	}
	kv := NewKeyValue(legacy, opened.WatchHandle(), opened.Streams())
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

//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds the race's rewrite at every member's store of it (testnats.Cluster.HoldRace).
func TestForcedOrderACursorWriteThatLosesToAReplicatingWriteIsCursorMoved(t *testing.T) {
	cluster := testnats.StartClusterOnMemoryFilesystem(t, 3)
	hooks := testnats.Hook(t)
	client, err := ConnectOwningStream([]string{cluster.Servers[0].URL()}, answered(t, WithReplicas(3), acknowledgementsUntilTheGiveUp(t))...)
	if err != nil {
		t.Fatalf("start on member %s: %v", cluster.Name(0), err)
	}
	t.Cleanup(client.Close)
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
