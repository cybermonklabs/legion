package store

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// The sweep of the write counts (SweepEmbeddingsWriteCounts): the rows of each UTC hour and class
// older than two hours fold into one row stamped at the hour's start, and the rows of the hours
// that ended more than 35 days ago are deleted. A pass consumes at most its limit of rows for each.

// writeCountRow is a row as a test reads it, its time in UTC.
type writeCountRow struct {
	at    time.Time
	class string
	n     int64
}

// stageWriteCount inserts one row of embeddings_write_counts as a pass of the sweep finds it.
func stageWriteCount(t *testing.T, database *Store, class string, n int64, at time.Time) {
	t.Helper()
	execFixture(t, context.Background(), database, "stage a write count",
		`insert into embeddings_write_counts (class, n, at) values ($1, $2, $3)`, class, n, at)
}

// writeCountRows is every row of embeddings_write_counts, by time, then class, then count.
func writeCountRows(t *testing.T, database *Store) []writeCountRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select at, class, n from embeddings_write_counts order by at, class, n`)
	if err != nil {
		t.Fatalf("read the write counts: %v", err)
	}
	var counts []writeCountRow
	for rows.Next() {
		var row writeCountRow
		if err := rows.Scan(&row.at, &row.class, &row.n); err != nil {
			t.Fatalf("scan a write count: %v", err)
		}
		row.at = row.at.UTC()
		counts = append(counts, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the write counts: %v", err)
	}
	return counts
}

// requireWriteCountRows fails unless embeddings_write_counts holds exactly want, as
// writeCountRows orders them.
func requireWriteCountRows(t *testing.T, database *Store, when string, want []writeCountRow) {
	t.Helper()
	if got := writeCountRows(t, database); !slices.EqualFunc(got, want, func(a, b writeCountRow) bool {
		return a.at.Equal(b.at) && a.class == b.class && a.n == b.n
	}) {
		t.Fatalf("%s the write counts are %v, want %v", when, got, want)
	}
}

// sweepWriteCounts runs one pass of the sweep with limit and fails unless it consumed and deleted
// the rows it was expected to.
func sweepWriteCounts(t *testing.T, database *Store, limit int, wantRolled, wantExpired int64) {
	t.Helper()
	rolled, expired, err := SweepEmbeddingsWriteCounts(context.Background(), database.Pool, limit)
	if err != nil {
		t.Fatalf("sweep the write counts: %v", err)
	}
	if rolled != wantRolled || expired != wantExpired {
		t.Fatalf("a pass of the sweep folded %d rows and deleted %d, want %d and %d", rolled, expired, wantRolled, wantExpired)
	}
}

// TestTheSweepFoldsTheCountsPastTwoHoursAndDeletesTheHoursPastThirtyFiveDays stages rows around
// both bounds, by the database's clock, and runs one pass: each UTC hour and class older than two
// hours that held more than one row holds one, at the hour's start, with its total, a row an
// earlier pass folded among them; one that held a single row keeps it as it was; the rows of the
// last two hours are as they were; and the rows of the hours that ended more than 35 days ago are
// gone. Each hour and class the sweep keeps holds the total it held before the pass.
func TestTheSweepFoldsTheCountsPastTwoHoursAndDeletesTheHoursPastThirtyFiveDays(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	now := databaseNow(t, database.Pool).UTC()
	fiveHours, threeHours := hourOf(now.Add(-5*time.Hour)), hourOf(now.Add(-3*time.Hour))
	thirtyFourDays := now.Add(-34 * 24 * time.Hour)
	recent, lessRecent := now.Add(-30*time.Minute), now.Add(-90*time.Minute)
	stageWriteCount(t, database, "insert", 2, fiveHours.Add(time.Minute))
	stageWriteCount(t, database, "insert", 3, fiveHours.Add(10*time.Minute))
	stageWriteCount(t, database, "update_keep", 4, fiveHours.Add(20*time.Minute))
	stageWriteCount(t, database, "update_keep", 1, fiveHours.Add(30*time.Minute))
	stageWriteCount(t, database, "delete", 1, fiveHours.Add(59*time.Minute))
	stageWriteCount(t, database, "update_embed", 3, fiveHours.Add(40*time.Minute))
	stageWriteCount(t, database, "update_embed", 4, fiveHours.Add(45*time.Minute))
	stageWriteCount(t, database, "insert", 10, threeHours) // folded by an earlier pass
	stageWriteCount(t, database, "insert", 5, threeHours.Add(5*time.Minute))
	stageWriteCount(t, database, "update_vector", 7, threeHours.Add(7*time.Minute))
	stageWriteCount(t, database, "update_vector", 2, recent)
	stageWriteCount(t, database, "update_vector", 3, lessRecent)
	stageWriteCount(t, database, "insert", 6, thirtyFourDays)
	stageWriteCount(t, database, "insert", 9, now.Add(-36*24*time.Hour))
	stageWriteCount(t, database, "delete", 8, hourOf(now.Add(-40*24*time.Hour))) // folded by an earlier pass
	before := hourlyWriteCounts(t, database)

	sweepWriteCounts(t, database, EmbeddingsWriteCountsSweepLimit, 8, 2)

	requireWriteCountRows(t, database, "after a pass", []writeCountRow{
		{thirtyFourDays, "insert", 6},
		{fiveHours, "insert", 5},
		{fiveHours, "update_embed", 7},
		{fiveHours, "update_keep", 5},
		{fiveHours.Add(59 * time.Minute), "delete", 1},
		{threeHours, "insert", 15},
		{threeHours.Add(7 * time.Minute), "update_vector", 7},
		{lessRecent, "update_vector", 3},
		{recent, "update_vector", 2},
	})
	kept := maps.Clone(before)
	for hour := range kept {
		if hour.hour.Before(hourOf(now.Add(-35 * 24 * time.Hour))) {
			delete(kept, hour)
		}
	}
	if after := hourlyWriteCounts(t, database); !maps.Equal(after, kept) {
		t.Fatalf("after a pass the hourly totals are %v, want those before it of the hours within 35 days, %v", after, kept)
	}
}

// TestTheSweepFoldsRowsOfOneHourAndClassWhereverTheyAreStamped stages, more than two hours ago,
// two rows of one class both stamped at their hour's start, as two passes that overlapped leave
// them or as two statements of a transaction whose now() is that instant write them, and a third
// such row of another class: one pass folds the two into one, and leaves the single row.
func TestTheSweepFoldsRowsOfOneHourAndClassWhereverTheyAreStamped(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	hour := hourOf(databaseNow(t, database.Pool).UTC().Add(-5 * time.Hour))
	stageWriteCount(t, database, "insert", 2, hour)
	stageWriteCount(t, database, "insert", 3, hour)
	stageWriteCount(t, database, "delete", 4, hour)

	sweepWriteCounts(t, database, EmbeddingsWriteCountsSweepLimit, 2, 0)
	requireWriteCountRows(t, database, "after a pass", []writeCountRow{{hour, "delete", 4}, {hour, "insert", 5}})
	sweepWriteCounts(t, database, EmbeddingsWriteCountsSweepLimit, 0, 0)
}

// TestTheSweepFoldsRowsJustPastTwoHoursAndLeavesThoseJustInside stages, by the database's clock,
// two inserts of one statement time two hours and a minute ago, and two deletes of one time two
// hours less a minute ago: the pass folds the inserts into one row and leaves both deletes. A try
// in which the deletes' time passed two hours before the pass ended, by the database's clock read
// after it, asserts nothing and stages again.
func TestTheSweepFoldsRowsJustPastTwoHoursAndLeavesThoseJustInside(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for try := 1; ; try++ {
		now := databaseNow(t, database.Pool).UTC()
		past, inside := now.Add(-2*time.Hour-time.Minute), now.Add(-2*time.Hour+time.Minute)
		for _, n := range []int64{2, 3} {
			stageWriteCount(t, database, "insert", n, past)
			stageWriteCount(t, database, "delete", n, inside)
		}
		rolled, expired, err := SweepEmbeddingsWriteCounts(context.Background(), database.Pool, EmbeddingsWriteCountsSweepLimit)
		if err != nil {
			t.Fatalf("sweep the write counts: %v", err)
		}
		if databaseNow(t, database.Pool).Before(inside.Add(EmbeddingsWriteCountsRollUpAge)) {
			if rolled != 2 || expired != 0 {
				t.Fatalf("the pass folded %d rows and deleted %d, want 2 and 0", rolled, expired)
			}
			requireWriteCountRows(t, database, "after a pass", []writeCountRow{{hourOf(past), "insert", 5}, {inside, "delete", 2}, {inside, "delete", 3}})
			return
		}
		if try == 3 {
			t.Fatal("the deletes' time passed two hours during each of three tries")
		}
		execFixture(t, context.Background(), database, "empty the write counts", `delete from embeddings_write_counts`)
	}
}

// rowsAFoldReads runs one fold of limit as the sweep runs it (foldWriteCounts) in a transaction it
// rolls back, and answers how many rows of embeddings_write_counts the statement read by a scan of
// the table or fetched through an index (pg_stat_xact_user_tables, which counts the transaction's
// own reads before any flush), and how many it folded.
func rowsAFoldReads(t *testing.T, database *Store, limit int) (read, folded int64) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fold: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if folded, err = foldWriteCounts(ctx, tx, limit); err != nil {
		t.Fatalf("fold the write counts: %v", err)
	}
	if err := tx.QueryRow(ctx, `select coalesce(seq_tup_read, 0) + coalesce(idx_tup_fetch, 0)
		from pg_stat_xact_user_tables where relid = 'public.embeddings_write_counts'::regclass`).Scan(&read); err != nil {
		t.Fatalf("read the fold's reads: %v", err)
	}
	return read, folded
}

// TestAFoldReadsABoundedPrefixOfABacklog stages a backlog of 100,000 rows of one hour five hours
// ago, with no statistics on the table yet, the state in which the planner would read all of them,
// and folds with a limit of 10: the fold consumes 10 rows and reads no more than its prefix, its
// limit and embeddingsWriteCountsGroups more, and the rows it deletes, however long the backlog.
// The fold's planner settings (foldWriteCounts) keep it on the index on at.
func TestAFoldReadsABoundedPrefixOfABacklog(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	hour := hourOf(databaseNow(t, database.Pool).UTC().Add(-5 * time.Hour))
	execFixture(t, context.Background(), database, "stage a backlog",
		`insert into embeddings_write_counts (class, n, at) select 'insert', 1, $1::timestamptz + make_interval(secs => g * 0.01) from generate_series(1, 100000) g`, hour)
	read, folded := rowsAFoldReads(t, database, 10)
	if bound := int64(10 + embeddingsWriteCountsGroups + 10); folded != 10 || read > bound {
		t.Fatalf("a fold of limit 10 over a backlog of 100,000 rows folded %d rows and read %d, want 10 folded and at most %d read", folded, read, bound)
	}
	t.Logf("the fold read %d rows", read)
}

// checkedClasses reads the classes the table's check constraint admits, from its definition.
func checkedClasses(t *testing.T, database *Store) []string {
	t.Helper()
	var definition string
	if err := database.Pool.QueryRow(context.Background(), `select pg_get_constraintdef(oid) from pg_constraint
		where conrelid = 'public.embeddings_write_counts'::regclass and contype = 'c' and pg_get_constraintdef(oid) like '%class%'`).Scan(&definition); err != nil {
		t.Fatalf("read the check of the classes: %v", err)
	}
	var classes []string
	for _, match := range regexp.MustCompile(`'([a-z_]+)'::text`).FindAllStringSubmatch(definition, -1) {
		classes = append(classes, match[1])
	}
	return classes
}

// TestAFoldPastManySingleRowGroupsStillFolds stages one row in each class the table's check admits
// (checkedClasses), whose count must be embeddingsWriteCountsClasses, for each hour from four hours
// ago back to 839 hours ago, 4,180 groups the fold leaves as they are with today's five classes,
// and two rows of one group three hours ago: a fold of limit 2 folds those two, however many
// single-row groups come before them, since it reads at least one row more than retention can hold
// groups.
func TestAFoldPastManySingleRowGroupsStillFolds(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	classes := checkedClasses(t, database)
	if len(classes) != embeddingsWriteCountsClasses {
		t.Fatalf("the table's check admits %d classes %v, and embeddingsWriteCountsClasses budgets %d; want them equal", len(classes), classes, embeddingsWriteCountsClasses)
	}
	now := databaseNow(t, database.Pool).UTC()
	execFixture(t, context.Background(), database, "stage single-row groups",
		`insert into embeddings_write_counts (class, n, at)
		 select c, 1, date_trunc('hour', $1::timestamptz - make_interval(hours => h), 'UTC')
		 from generate_series(4, 839) h, unnest($2::text[]) c`, now, classes)
	group := hourOf(now.Add(-3 * time.Hour)).Add(time.Minute)
	stageWriteCount(t, database, "insert", 2, group)
	stageWriteCount(t, database, "insert", 3, group.Add(time.Second))
	if _, folded := rowsAFoldReads(t, database, 2); folded != 2 {
		t.Fatalf("a fold of limit 2 past %d single-row groups folded %d rows, want the 2 of the one group that holds two", 836*len(classes), folded)
	}
}

// TestOnePassOfTheWriteCountsSweepConsumesAtMostItsLimit gives the sweep a limit of 3. Every row a
// pass deletes counts under it, a row an earlier pass folded included: of an hour holding three
// rows at its start and one after it, one pass folds the three oldest and the next folds the
// other two that are left; of five rows of another, later hour, the pass after that folds three
// and the next the rest. Of four rows of hours past retention, one pass deletes the three oldest
// and the next the last. A last pass finds nothing.
func TestOnePassOfTheWriteCountsSweepConsumesAtMostItsLimit(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	now := databaseNow(t, database.Pool).UTC()
	earlier, later := hourOf(now.Add(-6*time.Hour)), hourOf(now.Add(-5*time.Hour))
	expired := hourOf(now.Add(-36 * 24 * time.Hour))
	for _, n := range []int64{1, 2, 3} {
		stageWriteCount(t, database, "insert", n, earlier)
	}
	stageWriteCount(t, database, "insert", 4, earlier.Add(time.Minute))
	for minute := 1; minute <= 5; minute++ {
		stageWriteCount(t, database, "delete", 1, later.Add(time.Duration(minute)*time.Minute))
	}
	for minute := 1; minute <= 4; minute++ {
		stageWriteCount(t, database, "update_keep", 1, expired.Add(time.Duration(minute)*time.Minute))
	}

	sweepWriteCounts(t, database, 3, 3, 3)
	want := []writeCountRow{
		{expired.Add(4 * time.Minute), "update_keep", 1},
		{earlier, "insert", 6},
		{earlier.Add(time.Minute), "insert", 4},
	}
	for minute := 1; minute <= 5; minute++ {
		want = append(want, writeCountRow{later.Add(time.Duration(minute) * time.Minute), "delete", 1})
	}
	requireWriteCountRows(t, database, "after the first pass", want)
	sweepWriteCounts(t, database, 3, 2, 1)
	sweepWriteCounts(t, database, 3, 3, 0)
	sweepWriteCounts(t, database, 3, 3, 0)
	requireWriteCountRows(t, database, "after the passes", []writeCountRow{{earlier, "insert", 10}, {later, "delete", 5}})
	sweepWriteCounts(t, database, 3, 0, 0)
}

// TestTheSweepKeepsEveryRowOfAnHourUntilTheWholeHourIsPastRetention stages a row at the start of
// the hour the 35-day cutoff falls in, and one a microsecond before it: the pass deletes the
// second, whose hour has ended by the cutoff, and keeps the first, which a fold stamped at its
// hour's start may hold writes of that hour younger than 35 days in. A try whose cutoff moved to
// the next hour between the staging and the pass, by the database's clock read on either side,
// asserts nothing and stages again.
func TestTheSweepKeepsEveryRowOfAnHourUntilTheWholeHourIsPastRetention(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for try := 1; ; try++ {
		cutoffHour := hourOf(databaseNow(t, database.Pool).UTC().Add(-35 * 24 * time.Hour))
		stageWriteCount(t, database, "insert", 3, cutoffHour)
		stageWriteCount(t, database, "insert", 4, cutoffHour.Add(-time.Microsecond))
		rolled, expired, err := SweepEmbeddingsWriteCounts(context.Background(), database.Pool, EmbeddingsWriteCountsSweepLimit)
		if err != nil {
			t.Fatalf("sweep the write counts: %v", err)
		}
		if hourOf(databaseNow(t, database.Pool).UTC().Add(-35 * 24 * time.Hour)).Equal(cutoffHour) {
			if rolled != 0 || expired != 1 {
				t.Fatalf("the pass folded %d rows and deleted %d, want 0 and 1", rolled, expired)
			}
			requireWriteCountRows(t, database, "after a pass", []writeCountRow{{cutoffHour, "insert", 3}})
			return
		}
		if try == 3 {
			t.Fatal("the cutoff's hour moved during each of three tries")
		}
		execFixture(t, context.Background(), database, "empty the write counts", `delete from embeddings_write_counts`)
	}
}

// TestTheWriteCountsSweepRefusesALimitBelowTwo: a fold of fewer than two rows of one hour and class
// changes nothing, so a limit of one would never fold a pair.
func TestTheWriteCountsSweepRefusesALimitBelowTwo(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if _, _, err := SweepEmbeddingsWriteCounts(context.Background(), database.Pool, 1); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("a sweep with a limit of 1 answered %v, want a refusal of the limit", err)
	}
}
