package store

import (
	"context"
	"os"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testskip"
)

func testServerURL(t testing.TB) string {
	t.Helper()
	url := os.Getenv("BROKER_TEST_DATABASE_URL")
	if url == "" {
		testskip.SkipOutsideCI(t, "BROKER_TEST_DATABASE_URL must be set to run Postgres store tests")
	}
	return url
}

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
	opened, err := Open(ctx, testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	s := withTestDeadline(t, opened)
	defer s.Pool.Close()
	for range 2 {
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
