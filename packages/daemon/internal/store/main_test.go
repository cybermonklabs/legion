package store

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/testparallel"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// storeTestParallelism is how many of this package's tests run at once when the command line
// names no -parallel. A test calls t.Parallel as its first statement unless its first line says
// why it does not, in a `Not parallel:` comment (TestEveryTestCallsParallelOrSaysWhyNot fails a
// test that does neither): each opens a database of its own and its own pools on it, and none
// changes anything the whole process shares (the environment, the default logger, a package
// variable, flags) but the records of migrateThrough's templates, which tests share safely
// (emptyStores, a sync.Map, and migratedTemplates, under its lock). A pool holds the
// pool_max_conns LEGION_TEST_PG_DSN names, or testpool.PoolConns where it names none. Migrated
// fixtures share testdb.Template's admin pool; empty databases have their own admin connections,
// which also build and copy migrateThrough's templates. Four concurrent tests is the CI runner's
// own count and stays below the test server's connection limit on a large dev box.
//
// go test parses its flags inside m.Run, so a -parallel on the command line still wins.
const storeTestParallelism = 4

var (
	migratedStoreTemplate testdb.Template
	// migratedStoreMigrations counts the runs of migratedStoreTemplate's migration callback. The
	// template's sync.Once runs it before any Clone returns, so a test reads it race-free once it
	// has called migratedStore.
	migratedStoreMigrations int
)

// TestMain sets the package's default parallelism and owns its migrated fixtures' cleanup: the
// template migratedStore clones, and the per-version templates migrateThrough clones
// (dropMigratedTemplates).
func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(storeTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	code := migratedStoreTemplate.Main("legion_store_test", func(ctx context.Context, dsn string) error {
		migratedStoreMigrations++
		store, err := Open(ctx, dsn)
		if err != nil {
			return fmt.Errorf("open the template database: %w", err)
		}
		defer store.Close()
		_, err = store.Migrate(ctx)
		return err
	}, m.Run)
	os.Exit(dropMigratedTemplates(code))
}

// Every test of this package calls t.Parallel() as its first statement or says why not
// (storeTestParallelism, testparallel.Require).
func TestEveryTestCallsParallelOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	testparallel.Require(t, ".")
}
