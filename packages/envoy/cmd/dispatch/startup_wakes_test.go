package main

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

const wakeHealsWithin = 500 * time.Millisecond

type logReaders struct {
	events, queue map[string]<-chan struct{}
}

func (r logReaders) all() map[string]<-chan struct{} {
	all := maps.Clone(r.events)
	maps.Copy(all, r.queue)
	return all
}

func configuredWakes(t *testing.T, database *store.Store, hub *pglisten.Hub) *startupState {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	met, broker := metrics.New(), events.NewBroker()
	broker.TimeDeliveries(events.NewLiveDelivery(met, clock.Real()))
	state := &startupState{
		ctx: ctx, cancel: cancel, database: database, met: met, broker: broker, embedder: struct{ embed.Embedder }{},
		listenerHub: hub, natsClient: &envoybustest.Client{}, appCtx: &routes.AppContext{},
		mergeWindow: []string{"acme/widgets"}, runner: jobRunner{roles: roles.All},
		boot: bootConfig{
			ClickHouse: telemetry.Config{URL: "http://clickhouse.invalid"},
			Push:       pushSettings{key: &ecdsa.PrivateKey{}},
		},
	}
	state.configureWakes()
	return state
}

func wakesOn(t *testing.T, database *store.Store, hub *pglisten.Hub) (readers logReaders, runLogWaker func()) {
	t.Helper()
	state := configuredWakes(t, database, hub)
	return logReaders{
		events: map[string]<-chan struct{}{
			"the suggestion sweep":       state.wakes.events,
			"the private projects":       state.wakes.privateProjects,
			"the event store's projects": state.wakes.eventStore,
			"the merge window":           state.wakes.mergeWindow[1],
			"the keyword fill":           state.wakes.textVersionsEvents,
			"the push sender":            state.wakes.pushEvents,
			"the outbox":                 state.wakes.outboxEvents,
		},
		queue: map[string]<-chan struct{}{
			"the search items' worker":  state.wakes.searchItemsQueue,
			"the new files' text":       state.wakes.fileText.Fresh,
			"the older files' text":     state.wakes.fileText.Backlog,
			"the first words' builder":  state.wakes.versionWords[0],
			"the second words' builder": state.wakes.versionWords[1],
		},
	}, func() { runInBackground(t, "the process's read of the event log", state.logWaker.Run) }
}

func runInBackground(t *testing.T, what string, run func(context.Context)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, what+" to stop", stopped)
	})
}

func startLogWaker(t *testing.T, database *store.Store) logReaders {
	t.Helper()
	readers, runLogWaker := wakesOn(t, database, &pglisten.Hub{})
	runLogWaker()
	return readers
}

func receiveEach(t *testing.T, wakes map[string]<-chan struct{}, after string) {
	t.Helper()
	for reader, wake := range wakes {
		testwait.Receive(t, reader+" to be woken after "+after, wake)
	}
}

func requireAsleep(t *testing.T, wakes map[string]<-chan struct{}, after string) {
	t.Helper()
	for reader, wake := range wakes {
		select {
		case <-wake:
			t.Errorf("%s was woken by %s", reader, after)
		default:
		}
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

func queueSearchItem(ctx context.Context, t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, `insert into search_items_queue (kind, item_id) values ('issue', 'WAKE-1')`); err != nil {
		t.Fatalf("queue a search item: %v", err)
	}
}

func TestEachReaderIsWokenAfterTheCommitsItReadsWithNoNotification(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	readers := startLogWaker(t, storetest.SecondProcess(t, database))
	queueSearchItem(testwait.Context(t), t, database)
	receiveEach(t, readers.queue, "the commit of a queued search item with no event")
	requireAsleep(t, readers.events, "a queued search item")

	commitUnownedEvent(testwait.Context(t), t, database)
	receiveEach(t, readers.all(), "an event's commit")
}

type queueRead struct {
	connection int32
	began      string
}

func queueReadsAtALock(ctx context.Context, database *store.Store) ([]queueRead, error) {
	rows, err := database.Pool.Query(ctx, `
		select pid, query_start::text from pg_stat_activity
		where datname = current_database() and wait_event_type = 'Lock'
		  and query = 'select exists (select from public.search_items_queue)' order by pid`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (read queueRead, err error) {
		return read, row.Scan(&read.connection, &read.began)
	})
}

func awaitQueueReadsAtALock(t *testing.T, database *store.Store, processes int) (reads []queueRead) {
	t.Helper()
	ctx := testwait.ReadingContext(t)
	testwait.Until(t, "each process's read of the search queue to wait for its lock", func() (string, bool) {
		var err error
		if reads, err = queueReadsAtALock(ctx, database); err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d of %d", len(reads), processes), len(reads) == processes
	})
	return reads
}

func stillAtTheLock(ctx context.Context, t *testing.T, database *store.Store, reads []queueRead) bool {
	t.Helper()
	now, err := queueReadsAtALock(ctx, database)
	if err != nil {
		t.Fatalf("read which reads of the search queue wait for its lock: %v", err)
	}
	return slices.Equal(now, reads)
}

func TestALockedSearchQueueKeepsNoReaderOfTheEventLogAsleep(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	meter := testwait.StartStallMeter(t)
	readers := startLogWaker(t, storetest.SecondProcess(t, database)).events
	lock, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that locks the search queue: %v", err)
	}
	t.Cleanup(func() { _ = lock.Rollback(context.Background()) })
	if _, err := lock.Exec(ctx, `lock table search_items_queue in access exclusive mode`); err != nil {
		t.Fatalf("lock the search queue: %v", err)
	}
	first := awaitQueueReadsAtALock(t, database, 1)[0].connection
	for during := 0; during < 5; {
		reads := awaitQueueReadsAtALock(t, database, 1)
		if connection := reads[0].connection; connection != first {
			t.Errorf("the read of the locked search queue runs on connection %d, want %d: a read that ran out of time ended its connection", connection, first)
		}
		for _, wake := range readers {
			select {
			case <-wake:
			default:
			}
		}
		commitUnownedEvent(ctx, t, database)
		committed := time.Now()
		if stillAtTheLock(ctx, t, database, reads) {
			during++
		}
		for reader, wake := range readers {
			testwait.EndsByItsDeadline(t, meter, "the wake of "+reader+" after a commit, while another session locks the search queue", committed, time.Second, wake)
		}
	}
}

func TestTheNotificationOfACommitWakesNoReaderASecondTime(t *testing.T) {
	t.Parallel()
	const marker = "dispatch_wakes_test_marker"
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	hub := &pglisten.Hub{Owner: "dispatch wakes test", Dial: database.Pool.Listener}
	marked := hub.Wake(marker)
	readers, runLogWaker := wakesOn(t, storetest.SecondProcess(t, database), hub)
	runInBackground(t, "the listener hub", hub.Run)
	testwait.Receive(t, "the hub's LISTEN", marked)
	receiveEach(t, readers.all(), "the hub's LISTEN")

	commitUnownedEvent(ctx, t, database)
	queueSearchItem(ctx, t, database)
	for _, channel := range []string{events.EventsChannel, events.SearchQueueChannel, marker} {
		if _, err := database.Pool.Exec(ctx, `select pg_notify($1, '')`, channel); err != nil {
			t.Fatalf("notify %s: %v", channel, err)
		}
	}
	testwait.Receive(t, "a notification sent after those of the commits", marked)
	requireAsleep(t, readers.all(), "a notification, though the process's read of the log wakes it for the same commit")
	runLogWaker()
	receiveEach(t, readers.all(), "the process's read of the log")
}

func TestAReturnedArchitectCopyWakesTheOutboxThroughTheProcesssReadOfTheLog(t *testing.T) {
	t.Parallel()
	const marker = "dispatch_wakes_test_marker"
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	meter := testwait.StartStallMeter(t)
	commitUnownedEvent(ctx, t, database)
	hub := &pglisten.Hub{Owner: "dispatch wakes test", Dial: database.Pool.Listener}
	marked := hub.Wake(marker)
	readers, runLogWaker := wakesOn(t, storetest.SecondProcess(t, database), hub)
	outboxWake := readers.events["the outbox"]
	runInBackground(t, "the listener hub", hub.Run)
	testwait.Receive(t, "the hub's LISTEN", marked)
	receiveEach(t, readers.all(), "the hub's LISTEN")
	runLogWaker()
	testwait.Receive(t, "the outbox's wake for the event that the process's first read of the log finds", outboxWake)
	testwait.Quiet(t, "the outbox's wake", outboxWake, 500*time.Millisecond,
		"the process's read of the log runs on the real clock, and no state shows that it woke the outbox for the event it found first and will not wake it again")

	if _, err := database.Pool.Exec(ctx, `
		insert into outbox_architect_returns (stream_id, stream_sequence, event_id, subject, returned_at)
		select 'stream', 1, max(id), 'notifications.agent.old_architect', now() from events`); err != nil {
		t.Fatalf("return an architect copy: %v", err)
	}
	returned := time.Now()
	testwait.EndsByItsDeadline(t, meter, "the outbox's wake after a commit that returns an architect copy and appends no event", returned, time.Second, outboxWake)
}

func TestACommitThatAppendsAnEventAndReturnsAnArchitectCopyWakesTheOutboxOnce(t *testing.T) {
	t.Parallel()
	const marker = "dispatch_wakes_test_marker"
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	hub := &pglisten.Hub{Owner: "dispatch wakes test", Dial: database.Pool.Listener}
	marked := hub.Wake(marker)
	readers, runLogWaker := wakesOn(t, storetest.SecondProcess(t, database), hub)
	runInBackground(t, "the listener hub", hub.Run)
	testwait.Receive(t, "the hub's LISTEN", marked)
	receiveEach(t, readers.all(), "the hub's LISTEN")

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatalf("take the write's transaction id: %v", err)
	}
	var event int64
	if err := tx.QueryRow(ctx, `
		insert into events (seq, type, actor, payload, notify)
		values (0, 'wakes.test', '{"kind":"user","id":"alice"}', '{}', false)
		returning id`).Scan(&event); err != nil {
		t.Fatalf("insert an event: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into outbox_architect_returns (stream_id, stream_sequence, event_id, subject, returned_at)
		values ('stream', 1, $1, 'notifications.agent.old_architect', now())`, event); err != nil {
		t.Fatalf("return an architect copy in the event's transaction: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the event and the return: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `select pg_notify($1, '')`, marker); err != nil {
		t.Fatalf("notify %s: %v", marker, err)
	}
	testwait.Receive(t, "a notification sent after those of the commit", marked)
	requireAsleep(t, readers.all(), "the commit's notifications, whose wake the process's read of the log gives")

	runLogWaker()
	receiveEach(t, readers.events, "the process's read of the log")
	testwait.Quiet(t, "the outbox's second wake", readers.events["the outbox"], 500*time.Millisecond,
		"a second wake would come from a later read of the log, which runs on the real clock and marks no state")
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
	outbox := startLogWaker(t, process).events["the outbox"]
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

func TestEachSearchWorkerIsWokenByItsOwnChannel(t *testing.T) {
	t.Parallel()
	state := configuredWakes(t, storetest.Open(t), &pglisten.Hub{})
	for _, worker := range []struct {
		name, channel string
		wake, other   <-chan struct{}
	}{
		{"the search upkeep", upkeep.Channel, state.wakes.upkeep, state.wakes.embeddings},
		{"the embedding queue", embedqueue.WakeChannel, state.wakes.embeddings, state.wakes.upkeep},
	} {
		state.listenerHub.Signal(worker.channel)
		testwait.Receive(t, worker.name+" to be woken by "+worker.channel, worker.wake)
		select {
		case <-worker.other:
			t.Errorf("%s woke the other worker too", worker.channel)
		default:
		}
	}
}
