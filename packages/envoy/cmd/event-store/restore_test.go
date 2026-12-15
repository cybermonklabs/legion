//go:build unix

package main

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
)

func restoreStream(t *testing.T, nc *nats.Conn, js nats.JetStreamContext, snapshot testnats.StreamSnapshot) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := js.DeleteStream(streamName); err != nil {
		t.Fatal(err)
	}
	if err := testnats.RestoreStream(ctx, nc, streamName, snapshot); err != nil {
		t.Fatal(err)
	}
}

func snapshotStream(t *testing.T, nc *nats.Conn) testnats.StreamSnapshot {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	snapshot, err := testnats.SnapshotStream(ctx, nc, streamName)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}
