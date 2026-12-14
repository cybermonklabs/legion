package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// These tests make a write that keeps the daemon's record of a paced wake true fail at the real
// database, on the daemon's own asynchronous path, and read what its retry (writeAgainUntilMade)
// leaves behind: the let-out of a held catch-up (catchUpPacing.letOut).

// testWriteRetry is the wait these tests give the retry of a failed wake write in place of the
// daemon's wakeWriteRetry (catchUpPacing.retry), so a retry a test waits for comes within
// milliseconds rather than fifteen seconds.
const testWriteRetry = 20 * time.Millisecond

// refuseWrites makes pool's database refuse every update of table for which when, a trigger's
// WHEN condition over old and new, holds, as a database that cannot take a write refuses it, until
// the open it returns is called. A write refused here is the daemon's own write through the store,
// and so is each retry of it, which is refused as well while the gate stays shut. Whether the gate
// is open is a row of a table of its own (<table>_gate), which a write reads at its statement's
// start, so every write that begins after open lands. pool must be a database of the test's own
// (isolatedOutboxPool), since the trigger stays on it.
func refuseWrites(t *testing.T, pool *store.Pool, table, when string) (open func()) {
	t.Helper()
	ctx := context.Background()
	gate, refuse := table+"_gate", "refuse_"+table+"_write"
	for _, statement := range []string{
		`create table ` + gate + ` (opened boolean not null)`,
		`insert into ` + gate + ` (opened) values (false)`,
		`create function ` + refuse + `() returns trigger language plpgsql as $$
			begin
				if not (select opened from ` + gate + `) then
					raise exception 'the test refuses this write of ` + table + `';
				end if;
				return new;
			end $$`,
		`create trigger ` + refuse + ` before update on ` + table + ` for each row when (` + when + `)
			execute function ` + refuse + `()`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("make the writes of %s fail: %v", table, err)
		}
	}
	return func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `update `+gate+` set opened = true`); err != nil {
			t.Fatalf("let the writes of %s through: %v", table, err)
		}
	}
}

// A held catch-up's place is let out by the pacer, and the write that makes its row due at the
// let-out (catchUpPacing.release) is refused by the database. The place is spent, and nothing else
// gives the row a due moment before the next boot, so the let-out is made again until it lands
// (catchUpPacing.again). While the database refuses it the row stays held and its place is kept;
// once the database takes it, the row is due at the let-out's own moment with the turns its place
// waited recorded for its wake's line (record.ReleaseHeldCatchUp), its lane is woken once, and
// its place is forgotten.
//
// The negative control is the let-out with no retry (letOut's again replaced by its one try, whose
// failure is logged and nothing more): the row stays held at record.CatchUpHeldAt with its place
// kept, and the test fails waiting for the row to come due.
func TestARefusedLetOutOfAHeldCatchUpIsRetriedUntilTheRowIsDue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	const root = "LEGION-1"
	runningArchitect(t, pool, records, sup, root)
	clock := &waveClock{now: wakeOrigin}
	pacing := testCatchUpPacing(t, pool, wakepace.New(testWakeRate, testWakeBurst, nil), clock)
	logs := &syncBuffer{}
	pacing.log, pacing.retry = slog.New(slog.NewJSONHandler(logs, nil)), testWriteRetry
	var wokenMu sync.Mutex
	var woken []string
	pacing.wake = func(issue string, kind record.OutboxKind) {
		wokenMu.Lock()
		defer wokenMu.Unlock()
		woken = append(woken, issue+" "+string(kind))
	}
	// The fresh pacer's first turn is spent, so the held row waits for the next one.
	pacing.pacer.Join(wakepace.Second, wakepace.Rank{})
	id := pacedCatchUp(t, pool, records, root, 1, wakeOrigin, record.CatchUpHeldAt)
	open := refuseWrites(t, pool, "outbox", "old.next_at is distinct from new.next_at")

	type catchUpRow struct {
		nextAt, pacedAt time.Time
		turns           int
	}
	read := func() catchUpRow {
		t.Helper()
		var row catchUpRow
		if err := pool.QueryRow(ctx, `select next_at, (payload->>'paced_at')::timestamptz, coalesce((payload->>'paced_turns')::int, 0)
			from outbox where id = $1`, id).Scan(&row.nextAt, &row.pacedAt, &row.turns); err != nil {
			t.Fatalf("read the catch-up row: %v", err)
		}
		return row
	}
	kept := func() bool {
		pacing.mu.Lock()
		defer pacing.mu.Unlock()
		_, ok := pacing.places[id]
		return ok
	}

	pacing.hold(id, root)
	turn := wakeOrigin.Add(testWakeInterval)
	if at := pacing.estimate(id); !at.Equal(turn) {
		t.Fatalf("the held catch-up's place estimates %s; want the pacer's next turn, %s", at, turn)
	}
	// The let-out runs on the pacer's turn, here the test's own goroutine, and its first write is
	// refused there.
	letOutCatchUps(t, clock, 1)
	const releaseFailed = "wake: could not let out a held catch-up; trying again"
	if count(logs, releaseFailed) == 0 {
		t.Fatalf("the daemon's log = %q; want the let-out's refused write logged", logs.String())
	}
	if row, place := read(), kept(); !record.CatchUpIsHeld(row.nextAt) || !place {
		t.Fatalf("after its let-out was refused the row is due at %s and its place kept %t; want it held, with its place kept for the retry",
			row.nextAt, place)
	}

	open()
	testwait.Until(t, "the refused let-out to be made again until the row is due", func() (string, bool) {
		row, place := read(), kept()
		return fmt.Sprintf("row %d due at %s, place kept %t", id, row.nextAt, place), !record.CatchUpIsHeld(row.nextAt) && !place
	})
	if row := read(); !row.nextAt.Equal(turn) || !row.pacedAt.Equal(turn) || row.turns != 1 {
		t.Fatalf("the let-out catch-up is due at %s, paced at %s after %d turns; want due and paced at the let-out %s after its one turn",
			row.nextAt, row.pacedAt, row.turns, turn)
	}
	wokenMu.Lock()
	lanes := append([]string(nil), woken...)
	wokenMu.Unlock()
	if want := root + " " + string(record.OutboxKindNotice); len(lanes) != 1 || lanes[0] != want {
		t.Fatalf("the lanes woken = %q; want %q once, by the retry's commit", lanes, want)
	}
	if at := pacing.estimate(id); !at.IsZero() {
		t.Fatalf("the released catch-up's place estimates %s; want its place forgotten", at)
	}
}
