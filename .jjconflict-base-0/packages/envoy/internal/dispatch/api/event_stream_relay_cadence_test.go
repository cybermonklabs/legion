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

// The cadence a relay generation reads a gap on (eventGapReread), step by step: a gap only the
// read's own observation holds is re-read at once; a held one waits for the next notification,
// read without the coalescing window, or the fallback, which doubles while the horizon stands
// still and drops the eager read until it moves; an immediate re-read is never asked twice
// without the horizon moving between; and no gap schedules nothing.
func TestEventGapRereadCadence(t *testing.T) {
	t.Parallel()
	var gaps eventGapReread
	defer gaps.stop()
	for step, want := range []struct {
		safe     int64
		gap      events.Gap
		now      bool
		fallback time.Duration
		eager    bool
	}{
		{safe: 5, gap: events.GapUnproven, now: true, eager: true},
		{safe: 5, gap: events.GapHeld, fallback: eventRelayGapMin, eager: true},
		{safe: 5, gap: events.GapHeld, fallback: 2 * eventRelayGapMin},
		{safe: 5, gap: events.GapUnproven, fallback: 4 * eventRelayGapMin},
		{safe: 8, gap: events.GapHeld, fallback: eventRelayGapMin, eager: true},
		{safe: 9, gap: events.GapUnproven, now: true, eager: true},
		{safe: 9, gap: events.GapNone},
	} {
		gaps.schedule(want.safe, want.gap)
		due := gaps.due()
		var fallback time.Duration
		if gaps.timer != nil {
			fallback = gaps.wait
		}
		now := due != nil && due == gapRereadNow
		if now != want.now || fallback != want.fallback || gaps.eager != want.eager || (want.gap == events.GapNone && due != nil) {
			t.Fatalf("step %d (safe %d, gap %d): now %v, fallback %s, eager %v; want %v, %s, %v",
				step+1, want.safe, want.gap, now, fallback, gaps.eager, want.now, want.fallback, want.eager)
		}
	}
}

// A held gap whose horizon stands still is re-read on its fallback's schedule (eventGapBackoff),
// read by the delay it last used, through its cap twice: 10, 20, 40, 80, 160, 250 and 250 ms. A
// first delay above eventRelayGapMax, as a test sets one (eventGapReread.first), is the whole
// schedule: 400 and 400 ms. Each delay is the one the generation's schedule armed (gaps.wait), so
// a wrong base or cap at the relay fails it.
func TestAHeldGapsRereadWaitDoublesToItsCapAndAFirstAboveTheCapHoldsIt(t *testing.T) {
	t.Parallel()
	const ms = time.Millisecond
	for _, row := range []struct {
		name  string
		first time.Duration
		waits []time.Duration
	}{
		{name: "the relay's own first delay", waits: []time.Duration{10 * ms, 20 * ms, 40 * ms, 80 * ms, 160 * ms, 250 * ms, 250 * ms}},
		{name: "a first delay of 400 ms", first: 400 * ms, waits: []time.Duration{400 * ms, 400 * ms}},
	} {
		gaps := eventGapReread{first: row.first}
		var waits []time.Duration
		for range row.waits {
			gaps.schedule(5, events.GapHeld)
			waits = append(waits, gaps.wait)
		}
		gaps.stop()
		if !slices.Equal(waits, row.waits) {
			t.Errorf("%s: a gap held %d times with the horizon standing still is re-read after %v, want %v", row.name, len(row.waits), waits, row.waits)
		}
	}
}

// cadenceXid is the base of the transaction ids a cadenceHorizonDB script hands out: far above
// any the test Postgres has assigned, so a scripted read of the event writers proves every real
// observation before it, and a real read proves a scripted one only when it finds no event writer
// open at all.
const cadenceXid = uint64(1) << 40

// A relay with nothing to publish observes nothing; an event's notification wakes one read, whose
// observation sees the event but does not prove itself, and the relay observes again at once
// rather than after a delay: with no older event writer open, that second observation proves the
// first and the event is published. The script's observations never prove themselves
// (cadenceRow), so this holds the relay to the cadence whatever the test Postgres was doing. The
// relay's timers run on a fake clock of its own that the test moves, and its fallback is an hour,
// so only an immediate second observation can publish the event: a re-read after a delay waits on
// a timer the fake never reaches, and the second read is waited for with the fake standing still.
// Before the event and once it is published the relay is at rest, read from its state rather than
// from a span it observed nothing in: its last read left no immediate re-read, no notification is
// pending, and no timer of the relay's own is armed short of the hour (requireCadenceRelayAtRest).
// The test server writes no event (it seeds people alone), so nothing but the test's own commit
// notifies the relay.
func TestEventStreamRelayProvesItsOwnObservationAtOnce(t *testing.T) {
	t.Parallel()
	// No outbox beside the server: the relay runs on a fake clock (newRelayClock says why).
	_, database, deps := newTestServer(t, testServerOptions{})
	relay, fake, horizon, reads := newCadenceRelay(t, deps, database)
	subscription, _, _ := subscribeRelay(t, relay)
	requireCadenceRelayAtRest(t, relay, fake, reads, settleCadenceRelay(t, relay, fake, reads), "an idle relay")

	horizon.arm(eventHead(t, database)+1,
		cadenceObservation{writer: cadenceXid, xid: cadenceXid + 1},     // sees the event: unproven
		cadenceObservation{writer: cadenceXid + 2, xid: cadenceXid + 2}, // no older writer is open: proves it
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

// A gap an older event writer holds open is closed by that writer's commit notification: the
// read it wakes skips the coalescing window, since the events it publishes have waited already.
// Here a write holds the lower id open while the higher one commits; the relay's read of the
// higher one, and the immediate observation after it, find the write still open (the oldest event
// writer their reads find is the write's id), so the gap is held. The write's commit notifies,
// and the read it wakes proves both and publishes the two events in id order. The relay's timers,
// and its listener's waits, run on a fake clock of its own that the test moves (relayClock), its
// coalescing window is production's (eventRelayCoalesce) and its fallback an hour, and after the
// commit the fake stands still: the read the commit wakes must publish both events without arming
// the window, and one that arms it fails the test at the arm, however short the window, since the
// fake never reaches it.
// While the write is open the relay publishes nothing, read from its state: it has no read due
// (requireCadenceRelayAtRest), and it publishes only within a read, so its subscription is read
// once as it stands. The scripted proof applies only to an observation taken once the lower id is
// committed, so the script never claims the write ended before it did.
func TestEventStreamRelayClosesAHeldGapOnTheHoldersCommitNotification(t *testing.T) {
	t.Parallel()
	// No outbox beside the server: the relay runs on a fake clock (newRelayClock says why).
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "TEST", "Issue", "A spec")
	other := createInteractionIssue(t, handler, "OTHER", "Other issue", "A spec")
	// No write of the setup can notify the relay once its documents are settled. Only an insert
	// into events notifies it (events_notify, migration 0107, the one notifier of dispatch_events),
	// and only events.Broker inserts one. Each create appends its own events (project.created,
	// issue.created) in the transaction it commits before it answers. The one event writer an
	// issue create leaves to run past its answer is its spec's settlement: the create commits the
	// spec's doc_settlements_pending row with its seed and then arms the settlement
	// (docs.Service.ScheduleSettlement, after the test server's 20 ms settle window), which appends
	// any event it writes (an artifact.version, an ask's) in the transaction that deletes that row.
	// What else a create leaves running past its answer, its project's search term statistics
	// (ensureSearchTermStats), appends none. So once no pending row is left, every event of the
	// setup committed before the relay's start reads the log (firstRelayCursor) and LISTENs: none
	// stands above its first cursor, and none of their notifications reaches it.
	awaitNoSettlementPending(t, database)
	relay, fake, horizon, reads := newCadenceRelay(t, deps, database)
	subscription, _, _ := subscribeRelay(t, relay)
	// The listener's first LISTEN wakes one catch-up read, a coalescing window later; once it has
	// run with no wake pending, the next read is the one the higher id's commit wakes.
	settleCadenceRelay(t, relay, fake, reads)

	var low atomic.Int64
	committed := func() bool {
		var visible bool
		id := low.Load()
		return id != 0 && database.Pool.QueryRow(context.Background(), `select exists(select 1 from events where id = $1)`, id).Scan(&visible) == nil && visible
	}
	horizon.arm(eventHead(t, database)+1,
		cadenceObservation{writer: cadenceXid, xid: cadenceXid + 1},                      // the write (cadenceXid) is open: unproven
		cadenceObservation{writer: cadenceXid, xid: cadenceXid + 2},                      // it is still open: held
		cadenceObservation{writer: cadenceXid + 3, xid: cadenceXid + 3, when: committed}, // it has committed: proves both
	)
	lowID, high, commitLow := appendOutOfOrder(t, database, events.NewBroker(), issue.Key, other.Key)
	low.Store(lowID)
	nextCadenceRead(t, relay, fake, reads, "the read the higher id's commit wakes")
	held := testwait.Receive(t, "the relay's second observation, at once, with its clock standing still", reads)
	if held.gap != events.GapHeld {
		t.Fatalf("the second observation left gap %d, want %d: the write holding id %d still runs", held.gap, events.GapHeld, lowID)
	}
	// Each read takes one observation (Horizon.Safe), so the relay's two reads took the first two.
	if left := horizon.left(); left != 1 {
		t.Fatalf("the relay's two reads left %d of its 3 scripted observations, want 1: they took the first two", left)
	}
	// The relay publishes within a read, before it reports the read, and has no read due now, so
	// nothing it publishes can arrive later: the subscription is read as it stands.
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

// awaitNoSettlementPending waits until no document of the test's own database owes a settlement:
// doc_settlements_pending holds no row. A write that seeds or edits a document commits the row
// with the update, and the settlement covering that update deletes it in the transaction that
// commits the settlement's own writes, its events among them (docs' clearSettlementPending), so
// once no row is left every settlement armed before the wait began has committed. Its one bound
// is the test binary's deadline (testwait.Until).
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

// newCadenceRelay is a relay on a server of its own whose horizon observes through a
// cadenceHorizonDB, with production's coalescing window (eventStreamRelay.window, which a zero
// coalesce gives eventRelayCoalesce) and an hour for its fallback timer, both on the relayClock it
// returns (eventStreamRelay.clock), on which every wait of its listener runs too
// (pglisten.Listener.Clock). A test moves that clock past each coalescing window the relay arms,
// and sets no window of its own. reads receives each read the relay's generation makes, once that
// read's re-read is scheduled (eventStreamRelay.afterRead). Its cleanup ends the relay's lifetime
// and waits for the generation's goroutines to return (testwait.Returns).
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

// wakePending reports whether a notification waits for the relay's running generation (its wake
// signal is set), which the generation answers with a read next.
func wakePending(relay *eventStreamRelay) bool {
	relay.mu.Lock()
	defer relay.mu.Unlock()
	return relay.generation != nil && len(relay.generation.wake) > 0
}

// passCoalescingWindow moves fake to the end of the relay's coalescing window when the relay has
// armed one, a timer due window from the fake's present (run's sleep before a notification's
// read), asking and moving under one hold of the fake's lock (SetWhen). It moves nothing while a
// statement of the relay's listener is in flight, so no move ends a LISTEN, a ping or a close,
// as relayClock's own moves do not; the window is under the listener's ping timeout, so a
// statement that starts between that reading and the move is not ended by the move either. It
// answers the deadlines it read and whether it moved.
func passCoalescingWindow(fake *relayClock, window time.Duration) ([]time.Time, bool) {
	if fake.inFlight() > 0 {
		return fake.Armed(), false
	}
	return fake.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		end := now.Add(window)
		return end, slices.ContainsFunc(armed, end.Equal)
	})
}

// nextCadenceRead takes the relay's next read, moving fake past the relay's coalescing window when
// the relay arms one before it: a notification's read waits that window unless the read before it
// found a gap held. Its one bound is the test binary's deadline (testwait.Until).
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

// settleCadenceRelay takes the reads of the relay's start, moving fake past each coalescing window
// it arms, until a read leaves no immediate re-read, no notification is pending and no read is
// left untaken, and returns that read. The relay's start and the catch-up its listener's LISTEN
// wakes are over then. Its one bound is the test binary's deadline (testwait.Until).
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

// requireCadenceRelayAtRest fails the test when the relay has a read due after last, the read it
// reported last: an immediate re-read (last left a gap unproven), a notification pending, or a
// timer of the relay's own armed on fake short of its fallback (relay.gapFallback, an hour); or
// when it reported a read after last. Its generation reads only when one of the first three comes
// due (eventStreamRelay.run), so a relay with none observes nothing until a notification, however
// long it is left. The relay's listener waits on the same clock (pglisten.Listener.Clock), and its
// contexts, its statements and its wait for a notification, are not the relay's reads: they are
// set apart (relayOwnArmed), and every other deadline armed is held to the fallback, the relay's
// coalescing window, its retry and its fallback, the listener's redial backoff and any context the
// relay itself arms among them. relayClock counts a context as the listener's only when
// internal/pglisten arms it (relayClock.WithTimeout), so no wait of the relay's passes for one.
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

// relayOwnArmed answers every deadline armed on fake that none of the relay's listener's contexts
// holds: the relay's own sleeps (its coalescing window and its read's retry), any context that
// code outside internal/pglisten arms (relayClock.WithTimeout), and what NewTimer armed (the gap's
// fallback re-read, or the listener's redial backoff). It reads as awaitOneTimer does, once no
// statement of the listener is in flight and with the clock's generation unmoved between the
// count of statements and the copy of the counted waits, and reads again otherwise, so a statement
// that starts and ends between its reads is never taken for a timer of the relay's. what names the
// relay in the wait. Its one bound is the test binary's deadline (testwait.Until).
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

// cadenceHorizonDB observes through the real pool, so the relay starts and reads as it does in
// production. Once armed, each observation that sees an id at or above from has its transaction id
// and the oldest event writer its read found replaced by the next scripted observation's, so the
// test decides which observation proves which.
type cadenceHorizonDB struct {
	*store.Pool

	mu     sync.Mutex
	from   int64
	script []cadenceObservation
}

// cadenceObservation is one scripted transaction id and the oldest event writer's transaction id
// its read finds. when, if set, holds it back until it answers true: an observation taken before
// then keeps its real values.
type cadenceObservation struct {
	writer, xid uint64
	when        func() bool
}

func (db *cadenceHorizonDB) arm(from int64, script ...cadenceObservation) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.from, db.script = from, script
}

// left is how many scripted observations are still to be taken.
func (db *cadenceHorizonDB) left() int {
	db.mu.Lock()
	defer db.mu.Unlock()
	return len(db.script)
}

// Acquire hands out a connection of the pool on which the observations and marks the Horizon
// sends have their rows rewritten (cadenceResults).
func (db *cadenceHorizonDB) Acquire(ctx context.Context) (cadenceConn, error) {
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		return cadenceConn{}, err
	}
	return cadenceConn{HorizonConn: conn, db: db}, nil
}

// cadenceConn is a connection of a cadenceHorizonDB's pool.
type cadenceConn struct {
	events.HorizonConn
	db *cadenceHorizonDB
}

func (c cadenceConn) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return &cadenceResults{BatchResults: c.HorizonConn.SendBatch(ctx, batch), db: c.db}
}

// cadenceResults is an observation's results with its two rows rewritten (cadenceRow): the mark's,
// read first, and then the event writers'. scripted is the scripted observation the mark's row
// took, which the writers' row answers.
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

// cadenceRow scans one row of an observation. The mark's row (A, its created_at and X) has X
// rewritten with the next scripted observation's when the script is armed and A is at or above
// its from; the event writers' row then answers that observation's writer. A scripted
// observation never proves itself: its writer is at or below its X, so the script alone decides
// which observation proves which, whatever the test Postgres is doing.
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

// commitCadenceEvent commits one ownerless event in a transaction of its own, taking its
// transaction id first as Broker.Append does, and returns its id. Its insert notifies the relay.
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

// requireRelayPublishes requires the relay to publish exactly ids, in order. Each wait's one
// bound is the test binary's deadline (testwait.Receive).
func requireRelayPublishes(t *testing.T, subscription <-chan relayedEvent, ids ...int64) {
	t.Helper()
	for _, id := range ids {
		if event := testwait.Receive(t, fmt.Sprintf("the relay to publish event %d (of %v)", id, ids), subscription); event.Event.ID != id {
			t.Fatalf("the relay published event %d, want %d (of %v); 0 is its subscription's end", event.Event.ID, id, ids)
		}
	}
}
