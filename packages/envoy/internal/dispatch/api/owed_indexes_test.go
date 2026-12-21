package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// markedIndexBuild is a marked build of index on on, as the embedded set writes one.
func markedIndexBuild(index, on string) string {
	return "-- pgmigrate:non-transactional\ncreate index concurrently if not exists " + index + " on " + on + ";"
}

// owingStores answers two stores of two builds on one database of the test's own, a clone of
// storetest's template: earlier, whose set is the embedded one, and later, opened with files as
// extra migrations (store.WithExtraMigrations) and the large-table bound at 1 byte, and migrated,
// so its step records each marked build of files over a table that holds a row as owed, declares
// it, and builds none. Each name of files starts with a version past the embedded set's.
func owingStores(t *testing.T, files map[string]string) (earlier, later *store.Store) {
	t.Helper()
	earlier = storetest.Open(t)
	fsys := fstest.MapFS{}
	for name, text := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(text)}
	}
	later, err := store.Open(context.Background(), earlier.Pool.Config().ConnString(),
		store.WithLargeTableBytes(1), store.WithExtraMigrations(fsys))
	if err != nil {
		t.Fatalf("open the later build's store: %v", err)
	}
	testcleanup.Add(t, func() {
		testwait.Returns(t, "every connection of the later build's pool to come back, so the pool closes", later.Pool.Close)
	})
	if err := later.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate the later build's set: %v", err)
	}
	return earlier, later
}

// owedHoursAgo moves the applied_at of version and the owed_since of its declaration hours back
// on the database's clock, and answers that applied_at.
func owedHoursAgo(t *testing.T, database *store.Store, version int64, hours int) time.Time {
	t.Helper()
	ctx := context.Background()
	var applied time.Time
	if err := database.Pool.QueryRow(ctx, `update schema_migrations set applied_at = now() - make_interval(hours => $2)
		where version = $1 returning applied_at`, version, hours).Scan(&applied); err != nil {
		t.Fatalf("move the applied_at of %d back %d hours: %v", version, hours, err)
	}
	if _, err := database.Pool.Exec(ctx, `update index_build_declarations set owed_since = $2 where version = $1`, version, applied); err != nil {
		t.Fatalf("move the owed_since of %d's declaration back %d hours: %v", version, hours, err)
	}
	return applied
}

// indexStands says whether an index name stands in database's database, and whether it is valid.
func indexStands(t *testing.T, database *store.Store, name string) (found, valid bool) {
	t.Helper()
	err := database.Pool.QueryRow(context.Background(), `select i.indisvalid from pg_index i
		where i.indexrelid = to_regclass($1)`, name).Scan(&valid)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false
	}
	if err != nil {
		t.Fatalf("read whether %s stands: %v", name, err)
	}
	return true, valid
}

// connectOwn opens a connection of the test's own to database's database, closed when t ends.
func connectOwn(t *testing.T, database *store.Store) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(context.Background(), database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { conn.Close(context.Background()) })
	return conn
}

// startPartialIndexScan makes table, with an integer column id of 6,000 rows, unless it stands,
// and starts on a connection of its own a concurrent build of index, a partial index of id whose
// predicate calls api_sleep_row, an immutable function that sleeps 5 ms a row, so the build stays
// in its table scan. It waits until pg_stat_progress_create_index shows that build scanning table
// in the test's database, and answers the function that cancels the build and waits for its end;
// the test's end cancels it too.
func startPartialIndexScan(t *testing.T, database *store.Store, index, table string) (end func()) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `create or replace function api_sleep_row(i integer) returns boolean
		language plpgsql immutable as $$ begin perform pg_sleep(0.005); return true; end $$`); err != nil {
		t.Fatalf("make api_sleep_row: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, "create table if not exists "+table+" as select generate_series(1, 6000) id"); err != nil {
		t.Fatalf("make %s: %v", table, err)
	}
	conn := connectOwn(t, database)
	pid := conn.PgConn().PID()
	done := make(chan error, 1)
	go func() {
		_, err := conn.Exec(ctx, "create index concurrently "+index+" on "+table+" (id) where api_sleep_row(id)")
		done <- err
	}()
	testwait.Until(t, fmt.Sprintf("the partial build of %s to scan %s", index, table), func() (struct{}, bool) {
		var scanning bool
		err := database.Pool.QueryRow(ctx, `select exists (select from pg_stat_progress_create_index
			where pid = $1 and relid = to_regclass($2) and phase = 'building index: scanning table'
			  and datid = (select oid from pg_database where datname = current_database()))`, pid, table).Scan(&scanning)
		return struct{}{}, err == nil && scanning
	})
	ended := false
	end = func() {
		t.Helper()
		if ended {
			return
		}
		ended = true
		if _, err := database.Pool.Exec(ctx, "select pg_cancel_backend($1)", pid); err != nil {
			t.Fatalf("cancel the partial build of %s: %v", index, err)
		}
		if err := testwait.Receive(t, "the cancelled partial build to return", done); !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
			t.Fatalf("the cancelled partial build of %s returned %v, want SQLSTATE 57014", index, err)
		}
	}
	testcleanup.Add(t, end)
	return end
}

// linesOf is each record of records at level with message, in order.
func linesOf(records *logtest.Recorder, level slog.Level, message string) []slog.Record {
	var lines []slog.Record
	for _, record := range records.Records() {
		if record.Level == level && record.Message == message {
			lines = append(lines, record)
		}
	}
	return lines
}

// attrOf is the value of record's attribute key, and whether record has one.
func attrOf(record slog.Record, key string) (slog.Value, bool) {
	var value slog.Value
	var found bool
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key == key {
			value, found = attr.Value, true
			return false
		}
		return true
	})
	return value, found
}

// linesFor is each record of lines whose index attribute is index.
func linesFor(lines []slog.Record, index string) []slog.Record {
	var of []slog.Record
	for _, line := range lines {
		if value, ok := attrOf(line, "index"); ok && value.String() == index {
			of = append(of, line)
		}
	}
	return of
}

// recordedBuild is the build runOwedIndexBuildOn takes: database's BuildOwedIndexes, which also
// sends, on lasts, the last each call was given.
func recordedBuild(database *store.Store) (build func(context.Context, func(string) bool, []string) ([]string, error), lasts <-chan []string) {
	calls := make(chan []string, 16)
	return func(ctx context.Context, leftAlone func(string) bool, last []string) ([]string, error) {
		calls <- slices.Clone(last)
		return database.BuildOwedIndexes(ctx, leftAlone, last)
	}, calls
}

// startOwedIndexBuild runs runOwedIndexBuildOn with fake, build, retry and serving on a goroutine
// of its own, which the test's end stops and waits for.
func startOwedIndexBuild(t *testing.T, fake *clocktest.Fake, build func(context.Context, func(string) bool, []string) ([]string, error), retry time.Duration, serving <-chan struct{}) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runOwedIndexBuildOn(ctx, fake, build, retry, serving)
	}()
	testcleanup.Add(t, func() {
		stop()
		testwait.Receive(t, "the owed index build's loop to end with the test", done)
	})
}

// startOverdueCheck runs runIndexBuildOverdueCheckOn with fake, read, every and after on a
// goroutine of its own, and answers the function that stops it and waits for its end, which the
// test's end calls too.
func startOverdueCheck(t *testing.T, fake *clocktest.Fake, read func(context.Context) ([]store.OwedIndex, []store.DeclaredIndex, error), every, after time.Duration) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runIndexBuildOverdueCheckOn(ctx, fake, read, every, after)
	}()
	stop = func() {
		cancel()
		testwait.Receive(t, "the overdue check to end", done)
	}
	testcleanup.Add(t, stop)
	return stop
}

// A unique owed build over rows that share its key fails for good: the loop writes the failed line
// once, with the index and its table as schema.name, SQLSTATE 23505 and the error, runs its next
// round at once, and builds that index no more: on a fake clock moved through three retries it
// writes no second failed line and starts no second build, so one building line names the index.
// The failed build left no INVALID index.
func TestTheOwedIndexBuildWritesTheFailedLineOnceAndLeavesTheIndexAlone(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read the loop's lines.
	_, later := owingStores(t, map[string]string{
		"29991231000001_u.up.sql":   "create table u (k integer); insert into u select generate_series(1, 4000); insert into u values (1)",
		"29991231000002_u_k.up.sql": "-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists u_k on u (k);",
	})
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(time.Now())
	const retry = time.Minute
	serving := make(chan struct{})
	close(serving)
	build, lasts := recordedBuild(later)
	startOwedIndexBuild(t, fake, build, retry, serving)
	fake.AwaitArmed(t, "the loop's wait after the failed round and the round it ran at once", 1)
	for range 3 {
		fake.Advance(retry)
		fake.AwaitArmed(t, "the loop's wait after a later round", 1)
	}
	for round := 1; round <= 5; round++ {
		testwait.Receive(t, fmt.Sprintf("round %d's call", round), lasts)
	}
	select {
	case last := <-lasts:
		t.Fatalf("the loop ran a sixth round (last %q); want the failed round, the one at once and three retries", last)
	default:
	}
	failed := linesOf(records, slog.LevelError, indexBuildFailedLine)
	if len(failed) != 1 {
		t.Fatalf("the loop wrote %d failed lines; want 1", len(failed))
	}
	want := map[string]string{"index": "public.u_k", "table": "public.u", "sqlstate": "23505"}
	for key, value := range want {
		if got, ok := attrOf(failed[0], key); !ok || got.String() != value {
			t.Errorf("the failed line's %s is %v (present %t); want %q", key, got, ok, value)
		}
	}
	if value, ok := attrOf(failed[0], "error"); !ok || !store.ReadSQLState(errorOf(value)).Is(pgerrcode.UniqueViolation) {
		t.Errorf("the failed line's error is %v (present %t); want the build's SQLSTATE 23505", value, ok)
	}
	if building := linesFor(linesOf(records, slog.LevelInfo, "dispatch: building an owed index"), "public.u_k"); len(building) != 1 {
		t.Errorf("%d building lines name public.u_k; want 1", len(building))
	}
	if found, _ := indexStands(t, later, "u_k"); found {
		t.Error("an INVALID u_k stands after the loop's rounds; want the failed build's index dropped")
	}
}

// A failure no retry fixes that carries no SQLSTATE, as the runner's refusal of a relation of the
// index's name, writes the failed line with an empty sqlstate, and the round the loop runs at once
// after it leaves that index alone. The rounds are the test's own, so the loop meets that failure
// with no database.
func TestTheOwedIndexBuildWritesAnEmptySQLStateForAFailureThatCarriesNone(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read the loop's lines.
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	refusal := errors.New("a relation of the index's name stands that is not the index the build would make")
	leftAlone := make(chan bool, 2)
	calls := 0
	build := func(_ context.Context, alone func(string) bool, _ []string) ([]string, error) {
		calls++
		leftAlone <- alone("public.ib_x")
		if calls == 1 {
			return nil, &store.IndexBuildFailure{Index: "public.ib_x", Table: "public.t", Err: refusal}
		}
		return nil, nil
	}
	fake := clocktest.New(time.Now())
	serving := make(chan struct{})
	close(serving)
	startOwedIndexBuild(t, fake, build, time.Minute, serving)
	fake.AwaitArmed(t, "the loop's wait after the failed round and the round it ran at once", 1)
	first := testwait.Receive(t, "the failed round", leftAlone)
	second := testwait.Receive(t, "the round run at once", leftAlone)
	if first || !second {
		t.Errorf("the failed round left public.ib_x alone %t and the round after it %t; want false, then true", first, second)
	}
	failed := linesOf(records, slog.LevelError, indexBuildFailedLine)
	if len(failed) != 1 {
		t.Fatalf("the loop wrote %d failed lines; want 1", len(failed))
	}
	if value, ok := attrOf(failed[0], "sqlstate"); !ok || value.Kind() != slog.KindString || value.String() != "" {
		t.Errorf("the failed line's sqlstate is %v (present %t); want an empty string", value, ok)
	}
	if value, ok := attrOf(failed[0], "error"); !ok || !errors.Is(errorOf(value), refusal) {
		t.Errorf("the failed line's error is %v (present %t); want the refusal", value, ok)
	}
}

// The loop tries nothing until the process serves: with serving open it calls no build. Once
// serving closes, its first round finds the job's key held by another session and writes the
// wait at INFO with why; once the key is free, the round after the fake clock passes retry builds
// the owed index.
func TestTheOwedIndexBuildStartsOnceTheProcessServes(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read the loop's lines.
	_, later := owingStores(t, map[string]string{
		"29991231000001_s.up.sql":   "create table s (k integer); insert into s select generate_series(1, 10)",
		"29991231000002_s_k.up.sql": markedIndexBuild("s_k", "s (k)"),
	})
	ctx := context.Background()
	holder := connectOwn(t, later)
	if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", store.OwedIndexLockKey); err != nil {
		t.Fatalf("hold the owed build's key: %v", err)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(time.Now())
	const retry = time.Minute
	serving := make(chan struct{})
	build, lasts := recordedBuild(later)
	startOwedIndexBuild(t, fake, build, retry, serving)
	testwait.Quiet(t, "a call of the owed build", lasts, 500*time.Millisecond, "before serving closes the loop arms no clock wait, logs nothing and builds nothing, so neither the test's state nor a later action's effect shows that it tried nothing: only a span does")
	if found, _ := indexStands(t, later, "s_k"); found {
		t.Fatal("s_k stands before the process serves; want nothing built")
	}
	close(serving)
	testwait.Receive(t, "the first round once the process serves", lasts)
	fake.AwaitArmed(t, "the loop's wait after the round the held key turned away", 1)
	waits := linesOf(records, slog.LevelInfo, owedIndexBuildWaitsLine)
	if len(waits) != 1 {
		t.Fatalf("the loop wrote %d wait lines after the held round; want 1", len(waits))
	}
	if why, ok := attrOf(waits[0], "why"); !ok || !errors.Is(errorOf(why), store.ErrOwedIndexBuildHeld) {
		t.Errorf("the wait line's why is %v (present %t); want store.ErrOwedIndexBuildHeld", why, ok)
	}
	if found, _ := indexStands(t, later, "s_k"); found {
		t.Fatal("s_k stands after the held round; want nothing built")
	}
	var freed bool
	if err := holder.QueryRow(ctx, "select pg_advisory_unlock($1)", store.OwedIndexLockKey).Scan(&freed); err != nil || !freed {
		t.Fatalf("let the key go: %t, %v", freed, err)
	}
	fake.Advance(retry)
	testwait.Receive(t, "the round after the retry", lasts)
	fake.AwaitArmed(t, "the loop's wait after the round that built", 1)
	if found, valid := indexStands(t, later, "s_k"); !found || !valid {
		t.Fatalf("s_k found %t, valid %t after the round once the key was free; want it valid", found, valid)
	}
}

// jobLockWait is the backend of the owed build's session and the relation it waits to lock.
type jobLockWait struct {
	pid      uint32
	relation string
}

// awaitJobLockWait waits until the session of database's database whose application_name is
// store.IndexBuildApplication waits for a relation lock, and answers it with that relation.
func awaitJobLockWait(t *testing.T, database *store.Store) jobLockWait {
	t.Helper()
	return testwait.Until(t, "the owed build's session to wait for a relation lock", func() (jobLockWait, bool) {
		var wait jobLockWait
		err := database.Pool.QueryRow(context.Background(), `select pid, (select l.relation::regclass::text from pg_locks l
				where l.pid = pg_stat_activity.pid and l.locktype = 'relation' and not l.granted limit 1)
			from pg_stat_activity
			where datname = current_database() and application_name = $1 and `+lockwaittest.WaitingOn("relation"),
			store.IndexBuildApplication).Scan(&wait.pid, &wait.relation)
		return wait, err == nil
	})
}

// A retryable failure is written at WARN and tried again after retry, its index built after the
// others until a round builds it. H holds a and b in share mode, so each build waits for its table
// lock with no bound, and the test cancels the job's session at each wait (SQLSTATE 57014, no
// permanent class; the build's lock bound is a store field this package cannot reach). The first
// round meets a_k, in version order; the second, with a_k last, meets b_k; the third, with
// [a_k, b_k] last, meets a_k; so the fourth is given [b_k, a_k] last and, H committed, builds b_k
// first and then a_k; the fifth is given no last. Each cancelled round wrote one WARN line with the
// retry's error, and no round wrote a failed line.
func TestARetryableOwedBuildFailureIsLoggedAtWarnAndTriedAgain(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read the loop's lines.
	_, later := owingStores(t, map[string]string{
		"29991231000001_tables.up.sql": "create table a (k integer); insert into a select generate_series(1, 10); create table b (k integer); insert into b select generate_series(1, 10)",
		"29991231000002_a_k.up.sql":    markedIndexBuild("a_k", "a (k)"),
		"29991231000003_b_k.up.sql":    markedIndexBuild("b_k", "b (k)"),
	})
	ctx := context.Background()
	holder := connectOwn(t, later)
	h, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Exec(ctx, "lock table a, b in share mode"); err != nil {
		t.Fatalf("H's lock of a and b: %v", err)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(time.Now())
	const retry = time.Minute
	serving := make(chan struct{})
	close(serving)
	build, lasts := recordedBuild(later)
	startOwedIndexBuild(t, fake, build, retry, serving)
	for round, want := range []struct {
		last  []string
		table string
	}{
		{nil, "a"},
		{[]string{"public.a_k"}, "b"},
		{[]string{"public.a_k", "public.b_k"}, "a"},
	} {
		if round > 0 {
			fake.Advance(retry)
		}
		if last := testwait.Receive(t, fmt.Sprintf("round %d's call", round+1), lasts); !slices.Equal(last, want.last) {
			t.Fatalf("round %d was given last %q; want %q", round+1, last, want.last)
		}
		wait := awaitJobLockWait(t, later)
		if wait.relation != want.table {
			t.Fatalf("round %d's build waits to lock %s; want %s", round+1, wait.relation, want.table)
		}
		if _, err := later.Pool.Exec(ctx, "select pg_cancel_backend($1)", wait.pid); err != nil {
			t.Fatalf("cancel the job's session %d: %v", wait.pid, err)
		}
		fake.AwaitArmed(t, fmt.Sprintf("the loop's wait after round %d", round+1), 1)
		warned := linesOf(records, slog.LevelWarn, owedIndexBuildRetryLine)
		if len(warned) != round+1 {
			t.Fatalf("after round %d the loop wrote %d WARN lines; want %d", round+1, len(warned), round+1)
		}
		value, _ := attrOf(warned[round], "error")
		var retried *store.OwedIndexRetry
		if !errors.As(errorOf(value), &retried) || retried.Index != "public."+want.table+"_k" || !store.ReadSQLState(retried).Is(pgerrcode.QueryCanceled) {
			t.Fatalf("round %d's WARN line has the error %v; want the *store.OwedIndexRetry of public.%s_k with SQLSTATE 57014", round+1, value, want.table)
		}
	}
	if err := h.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	fake.Advance(retry)
	if last := testwait.Receive(t, "round 4's call", lasts); !slices.Equal(last, []string{"public.b_k", "public.a_k"}) {
		t.Fatalf("round 4 was given last %q; want [public.b_k public.a_k]", last)
	}
	fake.AwaitArmed(t, "the loop's wait after round 4", 1)
	fake.Advance(retry)
	if last := testwait.Receive(t, "round 5's call", lasts); len(last) != 0 {
		t.Fatalf("round 5 was given last %q; want none, since round 4 built both", last)
	}
	fake.AwaitArmed(t, "the loop's wait after round 5", 1)
	var started []string
	for _, line := range linesOf(records, slog.LevelInfo, "dispatch: building an owed index") {
		value, _ := attrOf(line, "index")
		started = append(started, value.String())
	}
	if want := []string{"public.a_k", "public.b_k", "public.a_k", "public.b_k", "public.a_k"}; !slices.Equal(started, want) {
		t.Errorf("the job started builds of %q; want %q", started, want)
	}
	for _, index := range []string{"a_k", "b_k"} {
		if found, valid := indexStands(t, later, index); !found || !valid {
			t.Errorf("%s found %t, valid %t after round 4; want it valid", index, found, valid)
		}
	}
	if failed := linesOf(records, slog.LevelError, indexBuildFailedLine); len(failed) != 0 {
		t.Errorf("the loop wrote %d failed lines; want none", len(failed))
	}
}

// errorOf is the error a log attribute holds, or nil.
func errorOf(value slog.Value) error {
	err, _ := value.Any().(error)
	return err
}

// requireOverdueLines fails t unless records hold want overdue lines for index, each with table,
// and, where since is not zero, owed_since since, and building.
func requireOverdueLines(t *testing.T, records *logtest.Recorder, index, table string, since time.Time, building bool, want int, when string) {
	t.Helper()
	lines := linesFor(linesOf(records, slog.LevelError, indexBuildOverdueLine), index)
	if len(lines) != want {
		t.Fatalf("%s the check wrote %d overdue lines for %s; want %d", when, len(lines), index, want)
	}
	for _, line := range lines {
		if value, ok := attrOf(line, "table"); !ok || value.String() != table {
			t.Errorf("%s an overdue line of %s names the table %v; want %s", when, index, value, table)
		}
		if value, ok := attrOf(line, "owed_since"); !ok || value.Kind() != slog.KindTime || (!since.IsZero() && !value.Time().Equal(since)) {
			t.Errorf("%s an overdue line of %s has owed_since %v; want %v", when, index, value, since)
		}
		if value, ok := attrOf(line, "building"); !ok || value.Kind() != slog.KindBool || value.Bool() != building {
			t.Errorf("%s an overdue line of %s has building %v; want %t", when, index, value, building)
		}
	}
}

// The check writes the overdue line at each read for each index owed past after: t1_k, owed 7
// hours, gets one line at the first read, with owed_since its version's applied_at and building
// false, and one more at the read after the fake clock moves an hour; t2_k, owed 1 hour, gets none;
// t3_k, owed 7 hours, whose build another session holds in its table scan, gets one at each read
// with building true.
func TestTheOverdueCheckWritesTheOverdueLineAtEachRead(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read the check's lines.
	_, later := owingStores(t, map[string]string{
		"29991231000001_tables.up.sql": `create table t1 (k integer); insert into t1 select generate_series(1, 10);
			create table t2 (k integer); insert into t2 select generate_series(1, 10);
			create table t3 (id integer); insert into t3 select generate_series(1, 6000)`,
		"29991231000002_t1_k.up.sql": markedIndexBuild("t1_k", "t1 (k)"),
		"29991231000003_t2_k.up.sql": markedIndexBuild("t2_k", "t2 (k)"),
		"29991231000004_t3_k.up.sql": markedIndexBuild("t3_k", "t3 (id)"),
	})
	t1Since := owedHoursAgo(t, later, 29991231000002, 7)
	owedHoursAgo(t, later, 29991231000003, 1)
	owedHoursAgo(t, later, 29991231000004, 7)
	startPartialIndexScan(t, later, "t3_k", "t3")
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(time.Now())
	startOverdueCheck(t, fake, owedIndexBuildReads(later), time.Hour, 6*time.Hour)
	fake.AwaitArmed(t, "the check's wait after its first read", 1)
	requireOverdueLines(t, records, "public.t1_k", "public.t1", t1Since, false, 1, "at the first read")
	requireOverdueLines(t, records, "public.t2_k", "public.t2", time.Time{}, false, 0, "at the first read")
	requireOverdueLines(t, records, "public.t3_k", "public.t3", time.Time{}, true, 1, "at the first read")
	fake.Advance(time.Hour)
	fake.AwaitArmed(t, "the check's wait after its second read", 1)
	requireOverdueLines(t, records, "public.t1_k", "public.t1", t1Since, false, 2, "at the second read")
	requireOverdueLines(t, records, "public.t2_k", "public.t2", time.Time{}, false, 0, "at the second read")
	requireOverdueLines(t, records, "public.t3_k", "public.t3", time.Time{}, true, 2, "at the second read")
}

// A failed read is written at ERROR with its error, and the check goes on: the test's reader fails
// its first read, so the check writes the read's failed line and no overdue line, and the read
// after the fake clock moves an hour writes the overdue line of t1_k, owed 7 hours.
func TestTheOverdueCheckGoesOnAfterAFailedRead(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read the check's lines.
	_, later := owingStores(t, map[string]string{
		"29991231000001_t1.up.sql":   "create table t1 (k integer); insert into t1 select generate_series(1, 10)",
		"29991231000002_t1_k.up.sql": markedIndexBuild("t1_k", "t1 (k)"),
	})
	since := owedHoursAgo(t, later, 29991231000002, 7)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	readFailure := errors.New("the test's reader fails its first read")
	reads := 0
	read := func(ctx context.Context) ([]store.OwedIndex, []store.DeclaredIndex, error) {
		reads++
		if reads == 1 {
			return nil, nil, readFailure
		}
		return owedIndexBuildReads(later)(ctx)
	}
	fake := clocktest.New(time.Now())
	startOverdueCheck(t, fake, read, time.Hour, 6*time.Hour)
	fake.AwaitArmed(t, "the check's wait after its failed read", 1)
	failed := linesOf(records, slog.LevelError, owedIndexReadFailedLine)
	if len(failed) != 1 {
		t.Fatalf("the check wrote %d read failed lines after the failed read; want 1", len(failed))
	}
	if value, ok := attrOf(failed[0], "error"); !ok || !errors.Is(errorOf(value), readFailure) {
		t.Errorf("the read failed line's error is %v (present %t); want the reader's", value, ok)
	}
	requireOverdueLines(t, records, "public.t1_k", "public.t1", since, false, 0, "after the failed read")
	fake.Advance(time.Hour)
	fake.AwaitArmed(t, "the check's wait after its second read", 1)
	requireOverdueLines(t, records, "public.t1_k", "public.t1", since, false, 1, "after the second read")
	if failed := linesOf(records, slog.LevelError, owedIndexReadFailedLine); len(failed) != 1 {
		t.Errorf("the check wrote %d read failed lines after the second read; want 1", len(failed))
	}
}

// An earlier build's check reports an index only a later build declared: the later build's step
// recorded t1_k as owed and declared it, and the earlier build's set lacks t1_k's migration, so
// its owed set does not hold it; with the declaration 7 hours old, the earlier build's check
// writes one overdue line at each of two reads. The later build's check, whose set owes t1_k and
// which reads its declaration too, writes one line at a read, not two.
func TestTheOverdueCheckReportsADeclarationItsSetLacks(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read the check's lines.
	earlier, later := owingStores(t, map[string]string{
		"29991231000001_t1.up.sql":   "create table t1 (k integer); insert into t1 select generate_series(1, 10)",
		"29991231000002_t1_k.up.sql": markedIndexBuild("t1_k", "t1 (k)"),
	})
	since := owedHoursAgo(t, later, 29991231000002, 7)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(time.Now())
	stop := startOverdueCheck(t, fake, owedIndexBuildReads(earlier), time.Hour, 6*time.Hour)
	fake.AwaitArmed(t, "the earlier build's check's wait after its first read", 1)
	requireOverdueLines(t, records, "public.t1_k", "public.t1", since, false, 1, "at the earlier build's first read")
	fake.Advance(time.Hour)
	fake.AwaitArmed(t, "the earlier build's check's wait after its second read", 1)
	requireOverdueLines(t, records, "public.t1_k", "public.t1", since, false, 2, "at the earlier build's second read")
	stop()
	laterFake := clocktest.New(time.Now())
	startOverdueCheck(t, laterFake, owedIndexBuildReads(later), time.Hour, 6*time.Hour)
	laterFake.AwaitArmed(t, "the later build's check's wait after its first read", 1)
	requireOverdueLines(t, records, "public.t1_k", "public.t1", since, false, 3, "at the later build's first read")
}
