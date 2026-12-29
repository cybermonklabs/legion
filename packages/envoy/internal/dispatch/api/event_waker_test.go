package api

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func wakeTestRelayAfterCommits(t testing.TB, served *server, atEnd func(func())) {
	t.Helper()
	var mu sync.Mutex
	var stop func()
	ended := false
	atEnd(func() {
		mu.Lock()
		defer mu.Unlock()
		ended = true
		if stop != nil {
			stop()
		}
	})
	served.eventRelay.dial = func(ctx context.Context) (*pgx.Conn, error) {
		mu.Lock()
		if !ended && stop == nil {
			run, closePool, err := hubtest.OpenEventWaker(served.deps.Store, served.eventRelay.wake)
			if err != nil {
				mu.Unlock()
				return nil, err
			}
			lifetime, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				defer close(done)
				run(lifetime)
			}()
			stop = func() {
				cancel()
				testwait.Receive(t, "the relay's event waker to stop", done)
				closePool()
			}
		}
		mu.Unlock()
		return served.deps.Store.Pool.Dedicated(ctx, store.RelayListenerApplicationName)
	}
}

func eventWakeAfterCommits(t testing.TB, database *store.Store, atEnd func(func())) <-chan struct{} {
	t.Helper()
	wake := make(chan struct{}, 1)
	atEnd(hubtest.RunEventWaker(t, database, func() { signalOnce(wake) }))
	return wake
}
