package store

import (
	"context"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func testServerURL(t testing.TB) string {
	t.Helper()
	url := os.Getenv("BROKER_TEST_DATABASE_URL")
	if url == "" {
		testdb.SkipOutsideCI(t, "BROKER_TEST_DATABASE_URL must be set to run Postgres store tests")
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

func TestGitHubWriteIntentsKeepOnlyPendingMetadata(t *testing.T) {
	s, err := Open(t.Context(), testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Pool.Close()
	if err := s.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Pool.Query(t.Context(), `select column_name from information_schema.columns
		where table_schema='public' and table_name='github_write_intents' order by ordinal_position`)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"fingerprint", "marker", "send_until", "expires_at", "uncertain"}
	if !slices.Equal(fields, want) {
		t.Errorf("GitHub write intent columns = %v, want only %v", fields, want)
	}
}

func TestGitHubWriteIntentArbitratesAcrossReplicas(t *testing.T) {
	ctx := t.Context()
	dsn := testDatabaseURL(t)
	first, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Pool.Close()
	if err := first.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	second, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Pool.Close()
	now := time.Now()
	key := [32]byte{1}
	claim := func(s *Store, at time.Time) (string, bool, bool, error) {
		return s.ClaimGitHubWrite(ctx, key, at, at.Add(45*time.Second), at.Add(5*time.Minute))
	}
	type attempt struct {
		marker            string
		send, recoverable bool
		err               error
	}
	var got [2]attempt
	var wg sync.WaitGroup
	for i, s := range []*Store{first, second} {
		wg.Go(func() {
			marker, send, recoverable, err := claim(s, now)
			got[i] = attempt{marker, send, recoverable, err}
		})
	}
	wg.Wait()
	a, b := got[0], got[1]
	if a.err != nil || b.err != nil || a.marker == "" || a.marker != b.marker || a.send == b.send || a.recoverable || b.recoverable {
		t.Fatalf("one replica must reserve the send and the other must wait: %+v, %+v", a, b)
	}
	if err := first.FinishGitHubWrite(ctx, key, a.marker, false); err != nil {
		t.Fatal(err)
	}
	if marker, send, recoverable, err := claim(second, now); err != nil || marker != a.marker || send || !recoverable {
		t.Fatalf("ambiguous send must be recovered, not repeated: %q %t %t %v", marker, send, recoverable, err)
	}
	next, send, _, err := claim(second, now.Add(5*time.Minute))
	if err != nil || !send || next == a.marker {
		t.Fatalf("expiry did not create a new intent: %q %t %v", next, send, err)
	}
	if err := first.FinishGitHubWrite(ctx, key, a.marker, true); err != nil {
		t.Fatal(err)
	}
	if marker, send, recoverable, err := claim(first, now.Add(5*time.Minute)); err != nil || marker != next || send || recoverable {
		t.Fatalf("late finish changed the new in-flight intent: %q %t %t %v", marker, send, recoverable, err)
	}
	if err := second.FinishGitHubWrite(ctx, key, next, true); err != nil {
		t.Fatal(err)
	}
	var pending int
	if err := first.Pool.QueryRow(ctx, `select count(*) from github_write_intents`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("settled writes left %d pending rows: %v", pending, err)
	}
	if _, send, _, err := claim(first, now); err != nil || !send {
		t.Fatalf("could not plant an expired row: %t %v", send, err)
	}
	if err := second.SweepGitHubWriteIntents(ctx, now.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := first.Pool.QueryRow(ctx, `select count(*) from github_write_intents`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("sweep left %d expired rows: %v", pending, err)
	}
}
