//go:build basebuild || twobuild

package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// lastMigrationOfTheReleaseBefore is the newest migration below 20261229095900_key_fills_ended, which refuses a
// database with work until the release before has ended its key fills.
const lastMigrationOfTheReleaseBefore = 20261227140000

// upgradeFromAnOlderRelease takes the data that an older build left to this release as an upgrade does: through the
// schema of the release before, whose server ends the key fills.
func upgradeFromAnOlderRelease(ctx context.Context, database *store.Store) error {
	if err := database.MigrateThrough(ctx, lastMigrationOfTheReleaseBefore); err != nil {
		return fmt.Errorf("migrate to the release before: %w", err)
	}
	if err := database.FillKeys(ctx, slog.New(slog.DiscardHandler)); err != nil {
		return fmt.Errorf("end the key fills of the release before: %w", err)
	}
	return database.Migrate(ctx)
}
