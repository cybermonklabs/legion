package store

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const storeTestParallelism = 4

var (
	migratedStoreTemplate   testdb.Template
	migratedStoreMigrations int
)

// TestMain sets the package's default parallelism and owns its migrated fixture's cleanup. The
// fixture is the head's schema: every migration, then the indexes of claims the daemon builds once
// it serves (Store.BuildClaimIndexes).
func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(storeTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	os.Exit(migratedStoreTemplate.Main("legion_store_test", func(ctx context.Context, dsn string) error {
		migratedStoreMigrations++
		store, err := Open(ctx, dsn)
		if err != nil {
			return fmt.Errorf("open the template database: %w", err)
		}
		defer store.Close()
		if _, err := store.Migrate(ctx); err != nil {
			return err
		}
		return store.BuildClaimIndexes(ctx)
	}, func() int { return testwait.Run(m) }))
}
