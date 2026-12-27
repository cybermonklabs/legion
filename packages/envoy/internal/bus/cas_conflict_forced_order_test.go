//go:build odatrace

package bus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
