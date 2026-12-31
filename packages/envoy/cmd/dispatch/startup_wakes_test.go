package main

import (
	"context"
	"crypto/ecdsa"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const wakeHealsWithin = 500 * time.Millisecond

func startLogWaker(t *testing.T, database *store.Store) map[string]<-chan struct{} {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	state := &startupState{
		ctx: ctx, cancel: cancel, database: database, met: metrics.New(),
		listenerHub: &pglisten.Hub{}, natsClient: &bus.Client{}, appCtx: &routes.AppContext{},
		mergeWindow: []string{"acme/widgets"}, runner: jobRunner{roles: roles.All},
		boot: bootConfig{
			ClickHouse: telemetry.Config{URL: "http://clickhouse.invalid"},
			Push:       pushSettings{key: &ecdsa.PrivateKey{}},
		},
	}
	state.configureWakes()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		state.logWaker.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the process's read of the event log to stop", stopped)
	})
	return map[string]<-chan struct{}{
		"the suggestion sweep":       state.wakes.events,
		"the Legion facts":           state.wakes.factsEvents,
		"the private projects":       state.wakes.privateProjects,
		"the event store's projects": state.wakes.eventStore,
		"the merge window":           state.wakes.mergeWindow[1],
		"the keyword fill":           state.wakes.textVersionsEvents,
		"the push sender":            state.wakes.pushEvents,
		"the search items' worker":   state.wakes.searchItemsEvents,
		"the new files' text":        state.wakes.fileText.Fresh,
		"the older files' text":      state.wakes.fileText.Backlog,
		"the outbox":                 state.wakes.outboxEvents,
	}
}

func commitUnownedEvent(ctx context.Context, t *testing.T, database *store.Store) {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin an event's write: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatalf("take the write's transaction id: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into events (seq, type, actor, payload, notify)
		values (0, 'wakes.test', '{"kind":"user","id":"alice"}', '{}', false)`); err != nil {
		t.Fatalf("insert an event: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the event: %v", err)
	}
}

func TestEveryReaderOfTheEventLogIsWokenAfterACommitWithNoNotification(t *testing.T) {
	t.Parallel()
	for _, write := range []struct {
		what   string
		commit func(ctx context.Context, t *testing.T, database *store.Store)
	}{
		{"an event", commitUnownedEvent},
		{"a queued search item with no event", func(ctx context.Context, t *testing.T, database *store.Store) {
			if _, err := database.Pool.Exec(ctx, `insert into search_items_queue (kind, item_id) values ('issue', 'WAKE-1')`); err != nil {
				t.Fatalf("queue a search item: %v", err)
			}
		}},
	} {
		t.Run(write.what, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			readers := startLogWaker(t, storetest.SecondProcess(t, database))
			write.commit(testwait.Context(t), t, database)
			for reader, wake := range readers {
				t.Run(reader, func(t *testing.T) {
					t.Parallel()
					testwait.Receive(t, reader+" to be woken after the commit of "+write.what, wake)
				})
			}
		})
	}
}

func TestAWakeWaitsForNoConnectionOfARequest(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	config := database.Pool.Config()
	config.MaxConns = 2
	opened, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open the process's shared pool: %v", err)
	}
	process := &store.Store{Pool: store.NewPool(opened)}
	t.Cleanup(process.Pool.Close)
	meter := testwait.StartStallMeter(t)
	outbox := startLogWaker(t, process)["the outbox"]
	horizon, err := process.Pool.Horizon()
	if err != nil {
		t.Fatalf("open the horizon's pool: %v", err)
	}
	for _, pool := range []interface {
		Acquire(context.Context) (*pgxpool.Conn, error)
		Stat() *pgxpool.Stat
	}{process.Pool, horizon} {
		for range pool.Stat().MaxConns() {
			conn, err := pool.Acquire(ctx)
			if err != nil {
				t.Fatalf("take a connection of the process: %v", err)
			}
			t.Cleanup(conn.Release)
		}
	}

	for range 5 {
		commitUnownedEvent(ctx, t, database)
		testwait.EndsByItsDeadline(t, meter, "the wake after a commit, while requests hold every connection of the shared and the horizon's pools",
			time.Now(), wakeHealsWithin, outbox)
	}
}
