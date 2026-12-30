//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func RunUntilStopped(t *testing.T, database *store.Store, run func(context.Context, *store.Store)) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		run(ctx, database)
	}()
	stop = func() {
		cancel()
		<-stopped
	}
	testcleanup.Add(t, stop)
	return stop
}
