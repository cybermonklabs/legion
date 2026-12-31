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

// issueStoppedByPrefix names issueStoppedByTemplate's clones; a clone asked for under it comes from
// the template's spare makers.
const issueStoppedByPrefix = "legion_store_stopped_by"

var (
	migratedStoreTemplate testdb.Template
	// issueStoppedByTemplate is a store migrated through IssueStoppedByVersion and no further, the
	// version whose way back TestTheStopMarksWayBackRefusesWhileAStopIsHeld runs at its own version.
	// It is built once, when a test first clones it.
	issueStoppedByTemplate testdb.Template
)

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(storeTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	os.Exit(migratedStoreTemplate.Main("legion_store_test", func(ctx context.Context, dsn string) error {
		store, err := Open(ctx, dsn)
		if err != nil {
			return fmt.Errorf("open the template database: %w", err)
		}
		defer store.Close()
		if _, err := store.Migrate(ctx); err != nil {
			return err
		}
		return store.BuildClaimIndexes(ctx)
	}, func() int {
		return issueStoppedByTemplate.Main(issueStoppedByPrefix, func(ctx context.Context, dsn string) error {
			store, err := Open(ctx, dsn)
			if err != nil {
				return fmt.Errorf("open the template database: %w", err)
			}
			defer store.Close()
			through, err := migrationsAtOrBelow(IssueStoppedByVersion)
			if err != nil {
				return err
			}
			_, err = store.pool.pg.Migrate(ctx, through)
			return err
		}, func() int { return testwait.Run(m) })
	}))
}
