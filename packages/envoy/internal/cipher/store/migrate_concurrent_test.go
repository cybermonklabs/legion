package store

import (
	"context"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Broker processes that migrate one empty schema at once record each migration once, with no
// error, whatever isolation their connections give a transaction by default: each runner's
// transaction begins before it waits on the migration lock, so a runner that waited while another
// made broker_schema_migrations and applied the set must see that work under the lock.
func TestBrokerMigratesOneEmptySchemaFromFourProcessesAtOnce(t *testing.T) {
	for _, isolation := range []string{"read committed", "repeatable read"} {
		t.Run(isolation, func(t *testing.T) {
			const rounds = 6
			for round := range rounds {
				migrateOneEmptySchemaAtOnce(t, round, isolation)
			}
		})
	}
}

func migrateOneEmptySchemaAtOnce(t *testing.T, round int, isolation string) {
	const processes = 4
	ctx := context.Background()
	set := fstest.MapFS{
		"migrations/0001_first.up.sql":  {Data: []byte("create table concurrent_first (id integer)")},
		"migrations/0002_second.up.sql": {Data: []byte("create table concurrent_second (id integer)")},
	}
	first := emptySchemaStore(t)
	defaultIsolation := func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["default_transaction_isolation"] = isolation
	}
	stores := make([]*Store, processes)
	for i := range stores {
		s, err := Open(ctx, first.Pool.Config().ConnString(), defaultIsolation)
		if err != nil {
			t.Fatalf("round %d: open process %d's store: %v", round, i, err)
		}
		defer s.Pool.Close()
		s.SetLockingDeadlineForTest(testDeadline(t))
		if err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			var got string
			if err := tx.QueryRow(ctx, "show transaction_isolation").Scan(&got); err != nil {
				return err
			}
			if got != isolation {
				t.Fatalf("round %d: a transaction of process %d that names no level runs at %q, want %s: else this case tests another default", round, i, got, isolation)
			}
			return nil
		}); err != nil {
			t.Fatalf("round %d: read process %d's default isolation: %v", round, i, err)
		}
		stores[i] = withTestDeadline(t, s)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, processes)
	for i, s := range stores {
		wg.Go(func() {
			<-start
			errs[i] = s.migrate(ctx, set)
		})
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("round %d, process %d: %v", round, i, err)
		}
	}
	var recorded int
	if err := first.Pool.QueryRow(ctx, "select count(*) from broker_schema_migrations where version in (1, 2)").Scan(&recorded); err != nil || recorded != 2 {
		t.Errorf("round %d: versions 1 and 2 recorded %d times in all (%v), want once each", round, recorded, err)
	}
}
