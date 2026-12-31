package store

import (
	"context"
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const storeTestParallelism = 4

var (
	migratedStoreTemplate   testdb.Template
	preTaskImportTemplate   testdb.Template
	migratedStoreMigrations int
)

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
	}, func() int {
		return preTaskImportTemplate.Main("legion_store_pre_import", migrateBeforeTaskImport, func() int {
			return testwait.Run(m)
		})
	}))
}

func migrateBeforeTaskImport(ctx context.Context, dsn string) error {
	all, err := migrations.All()
	if err != nil {
		return err
	}
	importAt := slices.IndexFunc(all, func(m migrations.Migration) bool {
		return m.Version == taskWorkflowImportsVersion
	})
	if importAt < 0 {
		return fmt.Errorf("no embedded task import migration %d", taskWorkflowImportsVersion)
	}
	st, err := Open(ctx, dsn)
	if err != nil {
		return fmt.Errorf("open the pre-import template database: %w", err)
	}
	defer st.Close()
	_, err = st.pool.pg.Migrate(ctx, all[:importAt])
	return err
}
