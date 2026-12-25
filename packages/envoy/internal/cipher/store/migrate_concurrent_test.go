package store

import (
	"context"
	"sync"
	"testing"
	"testing/fstest"
)

// Broker processes that migrate one empty schema at once record each migration once, with no
// error: each runner's transaction begins before it waits on the migration lock, so a runner that
// waited while another made broker_schema_migrations must find that table under the lock.
func TestBrokerMigratesOneEmptySchemaFromFourProcessesAtOnce(t *testing.T) {
	const rounds, processes = 6, 4
	ctx := context.Background()
	set := fstest.MapFS{"migrations/0001_first.up.sql": {Data: []byte("create table concurrent_first (id integer)")}}
	for round := range rounds {
		first := emptySchemaStore(t)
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
		if err := first.Pool.QueryRow(ctx, "select count(*) from broker_schema_migrations where version = 1").Scan(&recorded); err != nil || recorded != 1 {
			t.Errorf("round %d: version 1 recorded %d times (%v), want once", round, recorded, err)
		}
		for _, s := range stores[1:] {
			s.Pool.Close()
		}
	}
}
