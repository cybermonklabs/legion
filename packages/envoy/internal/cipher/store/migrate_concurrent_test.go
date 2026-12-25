package store

import (
	"context"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
)

// Broker processes that migrate one empty schema at once record each migration once, with no
// error, whatever isolation the database gives a transaction by default: each runner's transaction
// begins before it waits on the migration lock, so a runner that waited while another made
// broker_schema_migrations and applied the set must see that work under the lock.
func TestBrokerMigratesOneEmptySchemaFromFourProcessesAtOnce(t *testing.T) {
	for _, isolation := range []string{"read committed", "repeatable read"} {
		t.Run(isolation, func(t *testing.T) {
			migrateOneEmptySchemaAtOnce(t, "default_transaction_isolation="+strings.ReplaceAll(isolation, " ", "%20"))
		})
	}
}

func migrateOneEmptySchemaAtOnce(t *testing.T, param string) {
	const rounds, processes = 6, 4
	ctx := context.Background()
	set := fstest.MapFS{
		"migrations/0001_first.up.sql":  {Data: []byte("create table concurrent_first (id integer)")},
		"migrations/0002_second.up.sql": {Data: []byte("create table concurrent_second (id integer)")},
	}
	for round := range rounds {
		first := emptySchemaStore(t, param)
		stores := []*Store{first}
		for len(stores) < processes {
			another, err := Open(ctx, first.Pool.Config().ConnString())
			if err != nil {
				t.Fatalf("round %d: open another process's store: %v", round, err)
			}
			t.Cleanup(another.Pool.Close)
			stores = append(stores, another)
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
		for _, s := range stores[1:] {
			s.Pool.Close()
		}
	}
}
