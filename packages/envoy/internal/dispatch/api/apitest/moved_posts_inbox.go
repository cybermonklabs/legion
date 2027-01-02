//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func OpenMovedPostsBase(t *testing.T) *store.Store {
	t.Helper()
	return storetest.OpenFrom(t, "the base release's schema, before release one's migrations", func(databaseURL string) error {
		ctx := context.Background()
		earlier, err := store.Open(ctx, databaseURL)
		if err != nil {
			return err
		}
		defer earlier.Pool.Close()
		if err := storetest.MigrateThrough(ctx, earlier, storetest.MovedPostsBaseMigration); err != nil {
			return err
		}
		return storetest.RemoveOlderUpkeep(ctx, databaseURL)
	})
}
