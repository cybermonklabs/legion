//go:build testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
)

func StartSearchItemsWorker(t *testing.T, database *store.Store) {
	t.Helper()
	wake := hubtest.Wakes(t, database, core.EventsChannel)[0]
	apitest.RunUntilStopped(t, database, func(ctx context.Context, database *store.Store) {
		api.RunSearchItemsWorker(ctx, database, wake)
	})
}
