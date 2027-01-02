//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/search"
	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/logtest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func searchPagesOf(t *testing.T) (database *store.Store, started time.Time, blocks int64) {
	t.Helper()
	ctx := testwait.Context(t)
	database = storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		select 'comment', 'long', now(), 'comment', 'long', w.text, to_tsvector('english', w.text)
		  from (select string_agg(md5(n::text), ' ') as text from generate_series(1, 4000) n) w`); err != nil {
		t.Fatalf("write a row whose text is kept apart from the table: %v", err)
	}
	started, err := store.ReadServerStart(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, `select (pg_relation_size(c.oid) + pg_relation_size('search_items_search') + pg_relation_size(c.reltoastrelid)
		       + (select sum(pg_relation_size(i.indexrelid)) from pg_index i where i.indrelid = c.reltoastrelid))::bigint / 8192
		  from pg_class c where c.oid = 'search_items'::regclass and pg_relation_size(c.reltoastrelid) > 0`).Scan(&blocks); err != nil {
		t.Fatalf("read the pages of the table, its index by words, its long texts and their index: %v", err)
	}
	return database, started, blocks
}

// The first pass after a start of the database server reads every page of the table, of its index by words, of its long texts and of their index.
// A later pass for the same start reads none, and the first one after another start reads them all again.
//
// Negative control: a pass that is not recorded under the server's start reads the pages each time.
func TestTheSearchPagesAreReadOnceForEachStartOfTheDatabase(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, started, blocks := searchPagesOf(t)
	for _, pass := range []struct {
		name    string
		started time.Time
		want    int64
	}{
		{"the first pass", started, blocks},
		{"a second pass for the same start", started, 0},
		{"the first pass after a later start", started.Add(time.Second), blocks},
	} {
		if done, read, err := search.WarmSearchPagesForTest(ctx, clock.Real(), database, pass.started); !done || read != pass.want || err != nil {
			t.Errorf("%s: done %t with %d pages read, want true with %d: %v", pass.name, done, read, pass.want, err)
		}
	}
}

// A pass whose process stops leaves the start of the server unserved, and the next one reads every page.
//
// Negative control: a pass that is recorded before it has read the pages leaves the next one nothing to read.
func TestAPassOverTheSearchPagesCutShortIsLeftToTheNext(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, started, blocks := searchPagesOf(t)
	gate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if _, err := gate.Exec(ctx, `lock table search_items in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	passing, stop := context.WithCancel(ctx)
	defer stop()
	ended := make(chan bool, 1)
	go func() {
		done, _, _ := search.WarmSearchPagesForTest(passing, clock.Real(), database, started)
		ended <- done
	}()
	testwait.Until(t, "the pass to wait for the lock of search_items", func() (int, bool) {
		waiting, err := searchItemsLockWaits(ctx, gate)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting > 0
	})
	stop()
	if <-ended {
		t.Error("the pass that was stopped counts as done")
	}
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if read := testwait.Until(t, "the next pass to run once the session of the stopped one has freed the lease", func() (int64, bool) {
		done, read, _ := search.WarmSearchPagesForTest(ctx, clock.Real(), database, started)
		return read, done
	}); read != blocks {
		t.Errorf("the pass after the one that was stopped read %d pages, want %d", read, blocks)
	}
}

// searchItemsLockWaits counts the sessions that wait for a lock of search_items. It reads the locks of its own database
// alone: pg_locks holds those of every database on the server, and each copy of the template holds search_items under
// the same oid.
func searchItemsLockWaits(ctx context.Context, q store.Queryer) (waiting int, err error) {
	err = q.QueryRow(ctx, `select count(*) from pg_locks where relation = 'search_items'::regclass and not granted
		and database = (select oid from pg_database where datname = current_database())`).Scan(&waiting)
	return waiting, err
}

// TestTheSearchItemsWaitIsReadInItsOwnDatabase: every copy of the template holds search_items under the same oid, so a
// wait for it in another database is no wait in this one. The control reads the same wait in the database where it is.
func TestTheSearchItemsWaitIsReadInItsOwnDatabase(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	waits, quiet := storetest.Open(t), storetest.Open(t)
	gate, err := waits.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if _, err := gate.Exec(ctx, `lock table search_items in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := waits.Pool.Exec(ctx, `select count(*) from search_items`)
		done <- err
	}()
	testwait.Until(t, "a second session of the first database to wait for search_items", func() (int, bool) {
		waiting, err := searchItemsLockWaits(ctx, gate)
		return waiting, err == nil && waiting > 0
	})
	if waiting, err := searchItemsLockWaits(ctx, quiet.Pool); err != nil || waiting != 0 {
		t.Errorf("in the database where nobody waits, %d sessions wait for search_items (%v); want none", waiting, err)
	}
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the waiting session's read", done); err != nil {
		t.Fatalf("the waiting session: %v", err)
	}
}

type pagesLog struct{ logtest.Buffer }

// lines counts the closing line of a pass, the warning of a failed read and the last warning of a process that gives up.
func (l *pagesLog) lines() (counts [3]int) {
	for i, line := range []string{search.SearchPagesWarmLineForTest, search.SearchPagesWarmFailedLineForTest, search.SearchPagesWarmGivenUpLineForTest} {
		counts[i] = strings.Count(l.String(), line)
	}
	return counts
}

func searchPagesWarmer() (turn func(context.Context, clock.Clock, *store.Store) int64, log *pagesLog) {
	log = &pagesLog{}
	return search.SearchPagesWarmerForTest(slog.New(slog.NewTextHandler(log, nil))), log
}

// failedTurn runs a turn whose read of the pages waits for a lock, ends that read by calling end with the process ID of its session, and answers the pages that the turn read.
func failedTurn(t *testing.T, database *store.Store, turn func(context.Context, clock.Clock, *store.Store) int64, end string) int64 {
	t.Helper()
	ctx := testwait.Context(t)
	gate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if _, err := gate.Exec(ctx, `lock table search_items in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	ended := make(chan int64, 1)
	go func() { ended <- turn(ctx, clock.Real(), database) }()
	testwait.Until(t, "the turn to wait for the lock of search_items and its read to be ended", func() (int, bool) {
		var ends int
		if err := gate.QueryRow(ctx, `select count(*) filter (where `+end+`(pid)) from pg_locks
			where relation = 'search_items'::regclass and not granted and database = (select oid from pg_database where datname = current_database())`).Scan(&ends); err != nil {
			t.Fatal(err)
		}
		return ends, ends > 0
	})
	return testwait.Receive(t, "the turn whose read failed to end", ended)
}

// A pass in which a read of the pages fails is not recorded and writes no closing line: the process tries again at its next turn, and the turn that reads to the end does both.
// A process whose reads fail three times for one start of the server says so once and reads no more for it.
//
// A cancelled statement ends with the error that the server's statement timeout gives.
//
// Negative control: a pass that is recorded although a read failed leaves the next turn nothing to read, and a process without the limit reads the pages at its fourth turn.
func TestAFailedReadOfTheSearchPagesIsTriedAgainThreeTimes(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, started, blocks := searchPagesOf(t)
	recorded := func() bool {
		t.Helper()
		served, err := duty.PeriodServed(ctx, database.Pool, "search-pages-warm", started, time.Microsecond)
		if err != nil {
			t.Fatal(err)
		}
		return served
	}
	fail := func(turn func(context.Context, clock.Clock, *store.Store) int64, log *pagesLog, want [3]int) {
		t.Helper()
		if read := failedTurn(t, database, turn, "pg_cancel_backend"); read != 0 || recorded() || log.lines() != want {
			t.Fatalf("the turn whose read was cancelled: %d pages, recorded %t, closing lines, warnings and last warnings %v, want 0, false and %v", read, recorded(), log.lines(), want)
		}
	}
	failing, failed := searchPagesWarmer()
	for _, want := range [][3]int{{0, 1, 0}, {0, 2, 0}, {0, 3, 1}} {
		fail(failing, failed, want)
	}
	if read := failing(ctx, clock.Real(), database); read != 0 || failed.lines() != [3]int{0, 3, 1} {
		t.Errorf("the turn after three that failed: %d pages, lines %v, want 0 and no new line", read, failed.lines())
	}
	other, log := searchPagesWarmer()
	fail(other, log, [3]int{0, 1, 0})
	if read := testwait.Until(t, "the next turn to run once the lease is free", func() (int64, bool) {
		read := other(ctx, clock.Real(), database)
		return read, read > 0
	}); read != blocks || !recorded() || log.lines() != [3]int{1, 1, 0} || !strings.Contains(log.String(), `complete=true left_out=""`) {
		t.Errorf("the turn after one that failed: %d pages, recorded %t, lines %v, want %d, true and one closing line with nothing left out:\n%s", read, recorded(), log.lines(), blocks, log)
	}
}

// The database starts a second time while a pass reads the pages: the pass loses its session and is not recorded. The next turn reads every page again and is recorded for the second start.
//
// A function of the same name that the search_path puts first stands in for PostgreSQL's time of the start.
//
// Negative control: a process that keeps the start that it saw first reads the pages again and records them for that one.
func TestASecondStartDuringAPassOverTheSearchPagesIsServedByTheNext(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, started, blocks := searchPagesOf(t)
	turn, log := searchPagesWarmer()
	if read := failedTurn(t, database, turn, "pg_terminate_backend"); read != 0 || log.lines() != [3]int{0, 1, 0} {
		t.Fatalf("the turn whose session was ended: %d pages, lines %v, want 0 and one warning:\n%s", read, log.lines(), log)
	}
	second := started.Add(time.Minute)
	for _, statement := range []string{
		fmt.Sprintf(`create function public.pg_postmaster_start_time() returns timestamptz language sql as $$ select timestamptz '%s' $$`, second.Format(time.RFC3339Nano)),
		`alter database ` + pgx.Identifier{database.Pool.Config().ConnConfig.Database}.Sanitize() + ` set search_path = public, pg_catalog`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	database.Pool.Reset()
	if at, err := store.ReadServerStart(ctx, database.Pool); err != nil || !at.Equal(second) {
		t.Fatalf("the database started at %s (%v), want %s", at, err, second)
	}
	read := testwait.Until(t, "the next turn to run once the lease is free", func() (int64, bool) {
		read := turn(ctx, clock.Real(), database)
		return read, read > 0
	})
	var recorded time.Time
	if err := database.Pool.QueryRow(ctx, `select boundary from duty_passes where lease = 'search-pages-warm'`).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if read != blocks || !recorded.Equal(second) || log.lines() != [3]int{1, 1, 0} {
		t.Errorf("the turn after the second start: %d pages, recorded for %s, lines %v, want %d, %s and one closing line:\n%s", read, recorded, log.lines(), blocks, second, log)
	}
}

// brokenPageReads lists the relations as the database has them and fails at the first read of their pages.
type brokenPageReads struct{ store.Queryer }

func (q brokenPageReads) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	return q.Queryer.QueryRow(ctx, `select 1 / 0`)
}

// A read of the pages themselves that fails ends the pass with its error and without the closing line.
//
// Negative control: a pass that goes on with the next relation after a failed read writes the line.
func TestAFailedReadOfTheSearchPagesWritesNoClosingLine(t *testing.T) {
	t.Parallel()
	database, _, _ := searchPagesOf(t)
	log := &pagesLog{}
	read, err := search.LoadSearchPagesForTest(testwait.Context(t), clock.Real(), slog.New(slog.NewTextHandler(log, nil)), brokenPageReads{database.Pool}, 0)
	if err == nil || read != 0 || log.lines() != [3]int{} {
		t.Errorf("a pass whose first read of pages fails: %d pages, error %v, lines %v, want none, an error and no line", read, err, log.lines())
	}
}

// slowPageReads lets each read of pages take a while on the clock of the pass.
type slowPageReads struct {
	store.Queryer
	clock *clocktest.Fake
	each  time.Duration
}

func (q slowPageReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q.clock.Advance(q.each)
	return q.Queryer.QueryRow(ctx, sql, args...)
}

// A pass that reaches its limit of time ends after the read under way. Its closing line says that it is not complete, and tells the page that it had no time for from those that have no room in memory.
//
// Negative control: a pass without the limit reads that page too, and one with a single reason names the wrong one for some of them.
func TestAPassOverTheSearchPagesThatReachesItsTimeIsNotComplete(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, _, _ := searchPagesOf(t)
	all, err := store.ReadSearchPages(ctx, database.Pool, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.EnsureMeaningVectorPrewarm(ctx); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	want := all[0].Blocks + all[1].Blocks
	if _, err := tx.Exec(ctx, `select set_config('effective_cache_size', $1::bigint::text, true)`, want+1); err != nil {
		t.Fatal(err)
	}
	log, fake := &pagesLog{}, clocktest.New(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	read, err := search.LoadSearchPagesForTest(ctx, fake, slog.New(slog.NewTextHandler(log, nil)), slowPageReads{tx, fake, 6 * time.Minute}, 0)
	long, words := all[2].Blocks*8192, all[3].Blocks*8192
	left := fmt.Sprintf("long texts: 8192 of %[1]d bytes, out of time; long texts: %[2]d of %[1]d bytes, no room in memory; index by words: %[3]d of %[3]d bytes, no room in memory", long, long-8192, words)
	if err != nil || read != want || !strings.Contains(log.String(), fmt.Sprintf("seconds=720 complete=false left_out=%q", left)) {
		t.Errorf("a pass whose reads take 6 minutes each: %d pages (%v), want %d of the first two relations and a closing line that leaves out %q:\n%s", read, err, want, left, log)
	}
}

// A pass has 10 minutes, and where it has more to read than 40 MB/s do in them, the time that they take.
func TestThePassOverTheSearchPagesHasMoreTimeForMoreBytes(t *testing.T) {
	t.Parallel()
	for bytes, want := range map[int64]time.Duration{
		0:               10 * time.Minute,
		17_500_000_000:  10 * time.Minute,
		24_000_000_000:  10 * time.Minute,
		48_000_000_000:  20 * time.Minute,
		105_000_000_000: 43*time.Minute + 45*time.Second,
	} {
		if limit := search.SearchPagesWarmLimitForTest(bytes / 8192); limit < want-time.Second || limit > want {
			t.Errorf("a pass over %d bytes may take %s, want %s", bytes, limit, want)
		}
	}
}

// Where the relations together exceed effective_cache_size, the pass loads the last one that has room as far as it fits, and none after it.
// The long texts come before the index by words, of which a phrase reads little.
//
// The closing line says if the pass is complete and names what was left out, with its bytes and the reason.
//
// DISPATCH_SEARCH_PAGES_WARM_BYTES takes the place of effective_cache_size, where it is the smaller one and where it is the larger one. Without it the pass keeps to effective_cache_size.
//
// Negative control: a list without the limit names every page of all four, and one that leaves out what does not fit as a whole names no long text.
// A list that ignores the setting reads all four with the small value and one page with the large one, and one without effective_cache_size names every page where the setting is not set.
func TestTheSearchPagesStayWithinTheCacheOfTheDatabase(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, _, blocks := searchPagesOf(t)
	all, err := store.ReadSearchPages(ctx, database.Pool, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 4 || all[2].Name != "long texts" || all[2].Blocks < 2 {
		t.Fatalf("the pass reads %v, want four relations with two pages of long texts or more in third place", all)
	}
	if err := database.EnsureMeaningVectorPrewarm(ctx); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	before := all[0].Blocks + all[1].Blocks
	for _, limit := range []struct {
		cache, setting int64
		want           [4]int64
	}{
		{blocks, 0, [4]int64{all[0].Blocks, all[1].Blocks, all[2].Blocks, all[3].Blocks}},
		{blocks - all[3].Blocks, 0, [4]int64{all[0].Blocks, all[1].Blocks, all[2].Blocks, 0}},
		{before + 1, 0, [4]int64{all[0].Blocks, all[1].Blocks, 1, 0}},
		{blocks, before + 1, [4]int64{all[0].Blocks, all[1].Blocks, 1, 0}},
		{1, blocks, [4]int64{all[0].Blocks, all[1].Blocks, all[2].Blocks, all[3].Blocks}},
	} {
		if _, err := tx.Exec(ctx, `select set_config('effective_cache_size', $1::bigint::text, true)`, limit.cache); err != nil {
			t.Fatal(err)
		}
		pages, err := store.ReadSearchPages(ctx, tx, limit.setting*8192)
		if err != nil {
			t.Fatal(err)
		}
		for i, page := range pages {
			if page.Blocks != limit.want[i] || page.Left != all[i].Blocks-limit.want[i] {
				t.Errorf("with a cache of %d pages and a setting of %d the pass loads %d pages of the %s and leaves out %d, want %d and %d",
					limit.cache, limit.setting, page.Blocks, page.Name, page.Left, limit.want[i], all[i].Blocks-limit.want[i])
			}
		}
		log, left := &logtest.Buffer{}, []string{}
		for i, page := range all {
			if out := page.Blocks - limit.want[i]; out > 0 {
				left = append(left, fmt.Sprintf("%s: %d of %d bytes, no room in memory", page.Name, out*8192, page.Blocks*8192))
			}
		}
		read, err := search.LoadSearchPagesForTest(ctx, clock.Real(), slog.New(slog.NewTextHandler(log, nil)), tx, limit.setting*8192)
		if want := limit.want[0] + limit.want[1] + limit.want[2] + limit.want[3]; err != nil || read != want || !strings.Contains(log.String(), fmt.Sprintf("complete=%t left_out=%q", len(left) == 0, strings.Join(left, "; "))) {
			t.Errorf("with a cache of %d pages and a setting of %d the pass reads %d pages (%v), want %d and a closing line that leaves out %q:\n%s", limit.cache, limit.setting, read, err, want, left, log)
		}
	}
}
