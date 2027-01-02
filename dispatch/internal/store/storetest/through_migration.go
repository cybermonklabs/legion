package storetest

import (
	"context"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

// OpenThroughMigration opens a store whose schema holds the newest baseline and this tree's other
// migrations up to and including version, so that a test can write the rows of that schema before it applies the later ones.
func OpenThroughMigration(t testing.TB, version int) *store.Store {
	t.Helper()
	return OpenFrom(t, fmt.Sprintf("this tree's runner through %d (OpenThroughMigration)", version), func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		WithBuildDeadline(database)
		defer database.Pool.Close()
		return MigrateThrough(ctx, database, version)
	})
}
