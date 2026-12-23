package api

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEventGapRereadCadence(t *testing.T) {
	t.Parallel()
	var gaps eventGapReread
	defer gaps.stop()
	for step, want := range []struct {
		safe     int64
		gap      events.Gap
		now      bool
		fallback time.Duration
	}{
		{safe: 5, gap: events.GapUnproven, now: true},
		{safe: 5, gap: events.GapHeld, fallback: eventRelayGapMin},
		{safe: 5, gap: events.GapHeld, fallback: 2 * eventRelayGapMin},
		{safe: 5, gap: events.GapUnproven, fallback: 4 * eventRelayGapMin},
		{safe: 8, gap: events.GapHeld, fallback: eventRelayGapMin},
		{safe: 9, gap: events.GapUnproven, now: true},
		{safe: 9, gap: events.GapNone},
	} {
		gaps.schedule(want.safe, want.gap)
		due := gaps.due()
		var fallback time.Duration
		if gaps.timer != nil {
			fallback = gaps.wait
		}
		now := due != nil && due == gapRereadNow
		if now != want.now || fallback != want.fallback || (want.gap == events.GapNone && due != nil) {
			t.Fatalf("step %d (safe %d, gap %d): now %v, fallback %s; want %v, %s",
				step+1, want.safe, want.gap, now, fallback, want.now, want.fallback)
		}
	}
}

const cadenceXid = uint64(1) << 40

func TestEventStreamRelayProvesItsOwnObservationAtOnce(t *testing.T) {
	t.Parallel()
	_, database, deps := newTestServer(t, testServerOptions{})
	relay, fake, horizon, reads := newCadenceRelay(t, deps, database)
	subscription, _, _ := subscribeRelay(t, relay)
	requireCadenceRelayAtRest(t, relay, fake, reads, settleCadenceRelay(t, relay, fake, reads), "an idle relay")

	horizon.arm(eventHead(t, database)+1,
		cadenceObservation{writer: cadenceXid, xid: cadenceXid + 1},
		cadenceObservation{writer: cadenceXid + 2, xid: cadenceXid + 2},
	)
	id := commitCadenceEvent(t, database)
	if first := nextCadenceRead(t, relay, fake, reads, "the read the event's notification wakes"); first.gap != events.GapUnproven {
		t.Fatalf("the notification's read left gap %d, want %d: its observation sees the event and does not prove itself", first.gap, events.GapUnproven)
	}
	second := testwait.Receive(t, "the relay's second observation, at once, with its clock standing still", reads)
	requireRelayPublishes(t, subscription, id)
	if left := horizon.left(); left != 0 {
		t.Fatalf("the relay published after %d of its 2 scripted observations", 2-left)
	}
	requireCadenceRelayAtRest(t, relay, fake, reads, second, "the relay once it published")
}

func TestEventStreamRelayClosesAHeldGapOnTheHoldersCommitNotification(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "TEST", "Issue", "A spec")
	other := createInteractionIssue(t, handler, "OTHER", "Other issue", "A spec")
	awaitNoSettlementPending(t, database)
	relay, fake, horizon, reads := newCadenceRelay(t, deps, database)
	subscription, _, _ := subscribeRelay(t, relay)
	settleCadenceRelay(t, relay, fake, reads)

	var low atomic.Int64
	committed := func() bool {
		var visible bool
		id := low.Load()
		return id != 0 && database.Pool.QueryRow(context.Background(), `select exists(select 1 from events where id = $1)`, id).Scan(&visible) == nil && visible
	}
	horizon.arm(eventHead(t, database)+1,
		cadenceObservation{writer: cadenceXid, xid: cadenceXid + 1},
		cadenceObservation{writer: cadenceXid, xid: cadenceXid + 2},
		cadenceObservation{writer: cadenceXid + 3, xid: cadenceXid + 3, when: committed},
	)
	lowID, high, commitLow := appendOutOfOrder(t, database, events.NewBroker(), issue.Key, other.Key)
	low.Store(lowID)
	nextCadenceRead(t, relay, fake, reads, "the read the higher id's commit wakes")
	held := testwait.Receive(t, "the relay's second observation, at once, with its clock standing still", reads)
	if held.gap != events.GapHeld {
		t.Fatalf("the second observation left gap %d, want %d: the write holding id %d still runs", held.gap, events.GapHeld, lowID)
	}
	if left := horizon.left(); left != 1 {
		t.Fatalf("the relay's two reads left %d of its 3 scripted observations, want 1: they took the first two", left)
	}
	requireCadenceRelayAtRest(t, relay, fake, reads, held, "the relay holding the gap")
	select {
	case event := <-subscription:
		t.Fatalf("the relay published event %d while the write holding %d is open", event.Event.ID, lowID)
	default:
	}

	commitLow()
	window := fake.Now().Add(relay.window())
	if testwait.Until(t, "the relay to publish both events, or to arm its coalescing window", func() (string, bool) {
		switch {
		case len(subscription) >= 2:
			return "published", true
		case slices.ContainsFunc(fake.Armed(), window.Equal):
			return "window armed", true
		}
		return fmt.Sprintf("%d published, timers armed for %v", len(subscription), fake.Armed()), false
	}) != "published" {
		t.Fatalf("the read the write's commit notification woke waits the %s coalescing window (armed on the relay's clock for %s); want it read at once (eventGapReread.eager)",
			relay.window(), window.Format(time.RFC3339Nano))
	}
	requireRelayPublishes(t, subscription, lowID, high)
	if left := horizon.left(); left != 0 {
		t.Fatalf("the relay published after %d of its 3 scripted observations", 3-left)
	}
}

func awaitNoSettlementPending(t *testing.T, database *store.Store) {
	t.Helper()
	testwait.Until(t, "every document of the setup to be settled (the documents doc_settlements_pending still names)", func() (string, bool) {
		var pending []string
		if err := database.Pool.QueryRow(t.Context(), `
			select coalesce(array_agg(artifact_id::text order by artifact_id), '{}') from doc_settlements_pending
		`).Scan(&pending); err != nil {
			t.Fatalf("read doc_settlements_pending: %v", err)
		}
		return fmt.Sprint(pending), len(pending) == 0
	})
}

func newCadenceRelay(t *testing.T, deps Deps, database *store.Store) (*eventStreamRelay, *relayClock, *cadenceHorizonDB, <-chan relayRead) {
	t.Helper()
	horizon := &cadenceHorizonDB{Pool: database.Pool}
	served := directServer(deps)
	served.horizonOnce.Do(func() { served.eventHorizon = events.NewHorizon(horizon) })
	lifetime, stop := context.WithCancel(t.Context())
	relay := newEventStreamRelay(served, lifetime)
	fake := newRelayClock(t, relay)
	relay.gapFallback = time.Hour
	reads := make(chan relayRead, 64)
	relay.afterRead = func(safe int64, gap events.Gap) {
		select {
		case reads <- relayRead{safe: safe, gap: gap}:
		case <-lifetime.Done():
		}
	}
	testcleanup.Add(t, func() {
		stop()
		testwait.Returns(t, "the cadence relay's generation goroutines (its listener and its run) to return once its lifetime ended", relay.wait)
	})
	return relay, fake, horizon, reads
}

func wakePending(relay *eventStreamRelay) bool {
	relay.mu.Lock()
	defer relay.mu.Unlock()
	return relay.generation != nil && len(relay.generation.wake) > 0
}

func passCoalescingWindow(fake *relayClock, window time.Duration) ([]time.Time, bool) {
	if fake.inFlight() > 0 {
		return fake.Armed(), false
	}
	return fake.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		end := now.Add(window)
		return end, slices.ContainsFunc(armed, end.Equal)
	})
}

func nextCadenceRead(t *testing.T, relay *eventStreamRelay, fake *relayClock, reads <-chan relayRead, what string) relayRead {
	t.Helper()
	var taken relayRead
	testwait.Until(t, what, func() (string, bool) {
		select {
		case taken = <-reads:
			return fmt.Sprintf("%+v", taken), true
		default:
		}
		if armed, moved := passCoalescingWindow(fake, relay.window()); !moved {
			return fmt.Sprintf("no read; the fake at %s holds %v armed", fake.Now().Format(time.RFC3339Nano), armed), false
		}
		return "no read; moved the fake past the coalescing window", false
	})
	return taken
}

func settleCadenceRelay(t *testing.T, relay *eventStreamRelay, fake *relayClock, reads <-chan relayRead) relayRead {
	t.Helper()
	var last relayRead
	taken := 0
	testwait.Until(t, "the relay to come to rest after its start", func() (string, bool) {
		select {
		case last = <-reads:
			taken++
			rest := last.gap != events.GapUnproven && !wakePending(relay) && len(reads) == 0
			return fmt.Sprintf("%d reads, the last leaving gap %d", taken, last.gap), rest
		default:
		}
		passCoalescingWindow(fake, relay.window())
		return fmt.Sprintf("%d reads, waiting for the next", taken), false
	})
	return last
}

func requireCadenceRelayAtRest(t *testing.T, relay *eventStreamRelay, fake *relayClock, reads <-chan relayRead, last relayRead, what string) {
	t.Helper()
	if last.gap == events.GapUnproven {
		t.Fatalf("%s re-reads at once: its last read left gap %d", what, last.gap)
	}
	if wakePending(relay) {
		t.Fatalf("%s has a notification pending", what)
	}
	for _, at := range relayOwnArmed(t, fake, what) {
		if at.Sub(fake.Now()) < relay.gapFallback {
			t.Fatalf("%s has a timer armed for %s, %s from now, want none before its %s fallback", what, at.Format(time.RFC3339Nano), at.Sub(fake.Now()), relay.gapFallback)
		}
	}
	if untaken := len(reads); untaken != 0 {
		t.Fatalf("%s reported %d reads after its last, want none", what, untaken)
	}
}

func relayOwnArmed(t *testing.T, fake *relayClock, what string) []time.Time {
	t.Helper()
	return testwait.Until(t, what+": the deadlines armed beside its listener's contexts, none of the listener's statements in flight (the deadlines armed)", func() ([]time.Time, bool) {
		fake.mu.Lock()
		generation := fake.generation
		fake.mu.Unlock()
		if fake.inFlight() > 0 {
			return fake.Armed(), false
		}
		armed := fake.Armed()
		fake.mu.Lock()
		held := map[time.Time]int{}
		for _, waits := range []map[time.Time]int{fake.statements, fake.idle} {
			for at, n := range waits {
				held[at] += n
			}
		}
		moved := fake.generation != generation
		fake.mu.Unlock()
		if moved {
			return armed, false
		}
		return slices.DeleteFunc(slices.Clone(armed), func(at time.Time) bool {
			if held[at] > 0 {
				held[at]--
				return true
			}
			return false
		}), true
	})
}

type cadenceHorizonDB struct {
	*store.Pool

	mu     sync.Mutex
	from   int64
	script []cadenceObservation
}

type cadenceObservation struct {
	writer, xid uint64
	when        func() bool
}

func (db *cadenceHorizonDB) arm(from int64, script ...cadenceObservation) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.from, db.script = from, script
}

func (db *cadenceHorizonDB) left() int {
	db.mu.Lock()
	defer db.mu.Unlock()
	return len(db.script)
}

func (db *cadenceHorizonDB) Acquire(ctx context.Context) (cadenceConn, error) {
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		return cadenceConn{}, err
	}
	return cadenceConn{HorizonConn: conn, db: db}, nil
}

type cadenceConn struct {
	events.HorizonConn
	db *cadenceHorizonDB
}

func (c cadenceConn) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return &cadenceResults{BatchResults: c.HorizonConn.SendBatch(ctx, batch), db: c.db}
}

type cadenceResults struct {
	pgx.BatchResults
	db       *cadenceHorizonDB
	rows     int
	scripted *cadenceObservation
}

func (r *cadenceResults) QueryRow() pgx.Row {
	r.rows++
	return cadenceRow{Row: r.BatchResults.QueryRow(), results: r, writers: r.rows == 2}
}

type cadenceRow struct {
	pgx.Row
	results *cadenceResults
	writers bool
}

func (row cadenceRow) Scan(dest ...any) error {
	if err := row.Row.Scan(dest...); err != nil {
		return err
	}
	if row.writers {
		if scripted := row.results.scripted; scripted != nil {
			writer := strconv.FormatUint(scripted.writer, 10)
			*dest[0].(**string) = &writer
		}
		return nil
	}
	db := row.results.db
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.from == 0 || len(db.script) == 0 || *dest[0].(*int64) < db.from {
		return nil
	}
	next := db.script[0]
	if next.when != nil && !next.when() {
		return nil
	}
	db.script = db.script[1:]
	row.results.scripted = &next
	*dest[2].(*string) = strconv.FormatUint(next.xid, 10)
	return nil
}

func commitCadenceEvent(t *testing.T, database *store.Store) int64 {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the event's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var id int64
	if _, err := tx.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatalf("take the event's transaction id: %v", err)
	}
	if err := tx.QueryRow(ctx, `
		insert into events (seq, type, actor, payload, notify)
		values (0, 'relay.cadence', '{"kind":"user","id":"alice"}', '{}', false)
		returning id
	`).Scan(&id); err != nil {
		t.Fatalf("insert the event: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the event: %v", err)
	}
	return id
}

func requireRelayPublishes(t *testing.T, subscription <-chan relayedEvent, ids ...int64) {
	t.Helper()
	for _, id := range ids {
		if event := testwait.Receive(t, fmt.Sprintf("the relay to publish event %d (of %v)", id, ids), subscription); event.Event.ID != id {
			t.Fatalf("the relay published event %d, want %d (of %v); 0 is its subscription's end", event.Event.ID, id, ids)
		}
	}
}
