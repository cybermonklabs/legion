package store

import (
	"context"
	"os"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testskip"
)

// testServerURL is the URL BROKER_TEST_DATABASE_URL names. Where the variable is unset it skips t,
// and fails it on GitHub Actions, whose store_test starts its server (testskip.SkipOutsideCI).
// A test makes its databases on that server (testDatabaseURL, emptySchemaStore, passwordRole) and
// runs its own statements, roles' included, only in those, never in the database it names.
func testServerURL(t testing.TB) string {
	t.Helper()
	url := os.Getenv("BROKER_TEST_DATABASE_URL")
	if url == "" {
		testskip.SkipOutsideCI(t, "BROKER_TEST_DATABASE_URL must be set to run Postgres store tests")
	}
	return url
}

// testDatabaseURL is a new empty database on the BROKER_TEST_DATABASE_URL server
// (testdb.DatabaseOn), dropped when the test ends, skipping t when the variable is unset. Each call
// makes another database, so a test that needs one database in two places calls it once. Every
// migration takes the broker's advisory lock, which Postgres holds for the whole database, so a
// test here migrates in a database of its own rather than in the one the variable names, where the
// migrations of every other test and of every other run on the server would hold it too.
func testDatabaseURL(t *testing.T, params ...string) string {
	t.Helper()
	testServerURL(t)
	pool, err := testAdminPool()
	if err != nil {
		t.Fatalf("open the test database admin pool: %v", err)
	}
	return pool.DatabaseOn(t, "", "broker_store_test", params...)
}

var testAdminPool = sync.OnceValues(func() (*testdb.AdminPool, error) {
	return testdb.OpenAdminPool(os.Getenv("BROKER_TEST_DATABASE_URL"))
})

func TestMigrateIsIdempotent(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Pool.Close()
	for range 2 {
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
