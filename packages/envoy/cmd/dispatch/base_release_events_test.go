//go:build basebuild || e2e

package main

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func migrateEventsOfTheBaseRelease(t *testing.T, ctx context.Context, databaseURL string) {
	t.Helper()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the base release's database: %v", err)
	}
	defer database.Pool.Close()
	storetest.WithTestDeadline(t, database)
	if err := storetest.MigrateOlderEvents(ctx, database); err != nil {
		t.Fatalf("migrate the base release's database: %v", err)
	}
}
