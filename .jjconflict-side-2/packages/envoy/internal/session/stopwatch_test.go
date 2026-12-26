package session

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openWatchedRegistry(t *testing.T, uri string) *SessionRegistry {
	t.Helper()
	conn := bustest.Connect(t, uri)
	t.Cleanup(conn.Close)
	registry, err := OpenSessionRegistry(t.Context(), conn, WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := registry.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for the session cache: %v", err)
	}
	return registry
}

func TestStopWatchMakesNoRequestOfTheServer(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	registry := openWatchedRegistry(t, uri)

	thaw := srv.Freeze(t)
	t.Cleanup(thaw)

	testwait.Returns(t, "StopWatch to return while the server is frozen", registry.StopWatch)
}

func TestStopWatchIsFinal(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	conn := bustest.Connect(t, uri)
	t.Cleanup(conn.Close)
	registry, err := OpenSessionRegistry(t.Context(), conn, WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := registry.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for the session cache: %v", err)
	}

	registry.StopWatch()
	_, stoppedEpoch := registry.watcher.Handle()
	if err := registry.Rewatch(context.Background(), conn); err != nil {
		t.Fatalf("Rewatch after StopWatch: %v", err)
	}
	if _, now := registry.watcher.Handle(); now != stoppedEpoch {
		t.Fatalf("Rewatch changed the bucket epoch after StopWatch: %d -> %d", stoppedEpoch, now)
	}
	if err := conn.Drain(); err != nil {
		t.Fatalf("drain: %v", err)
	}
	testwait.Until(t, "the NATS connection to close after drain", func() (bool, bool) {
		closed := conn.IsClosed()
		return closed, closed
	})
	if err := registry.WatchErr(); err != nil {
		t.Fatalf("the registry reports a failed watcher after StopWatch: %v", err)
	}
}

type lockedWriter = logtest.Buffer
