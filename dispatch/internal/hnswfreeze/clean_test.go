package hnswfreeze

import (
	"context"
	"log/slog"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/pgmigrate"
	"github.com/cybermonklabs/legion/internal/testkit/logtest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog"
)

// wornPartitions makes partitions of meaning_vectors, each with a graph, and removes rows from them
// on one session, which sends its counts to the statistics at once.
type wornPartitions struct {
	t    *testing.T
	conn *pgxpool.Conn
}

func newWornPartitions(t *testing.T, db *store.Store) wornPartitions {
	t.Helper()
	conn, err := db.Pool.Acquire(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Release)
	return wornPartitions{t, conn}
}

func (w wornPartitions) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.conn.Exec(testwait.Context(w.t), sql, args...); err != nil {
		w.t.Fatalf("%s: %v", sql, err)
	}
}

func (w wornPartitions) make(partition string, rows int) {
	w.t.Helper()
	w.exec(`create table public.` + partition + ` partition of public.meaning_vectors for values in ('` + partition + `')
		with (autovacuum_enabled = false)`)
	w.exec(`insert into public.meaning_vectors (project_key, kind, id, owner_id, model, embedding)
		select $1, 'issue', 'row-' || i, 'row-' || i, 'm', (array[i::real] || array_fill(1::real, array[1535]))::public.halfvec(1536)
		from generate_series(1, $2::int) i`, partition, rows)
	w.exec(`create index on public.` + partition + ` using hnsw (embedding_prefix public.halfvec_cosine_ops)`)
}

func (w wornPartitions) remove(partition string, rows int) {
	w.t.Helper()
	w.exec(`delete from public.`+partition+` where id in (select id from public.`+partition+` order by id limit $1)`, rows)
	w.exec(`select pg_stat_force_next_flush()`)
	w.exec(`select 1`)
	var dead int
	if err := w.conn.QueryRow(testwait.Context(w.t), `select pg_stat_get_dead_tuples($1::text::regclass)`, "public."+partition).Scan(&dead); err != nil || dead != rows {
		w.t.Fatalf("the statistics count %d dead rows in %s (%v), want %d", dead, partition, err, rows)
	}
}

// cleanings is the lines of the vacuum step in output, each as "table outcome index_scans", and with
// "freeze" behind it where the vacuum froze the partition too.
func cleanings(output string) (lines []string) {
	for _, line := range dispatchlog.ServerLinesEitherForm(output) {
		if line.Message != "dispatch: meaning graph vacuum" {
			continue
		}
		table, _ := line.Field("table")
		outcome, _ := line.Field("outcome")
		scans, _ := line.Field("index_scans")
		text := strings.TrimSpace(table + " " + outcome + " " + scans)
		if freeze, _ := line.Field("freeze"); freeze == "true" {
			text += " freeze"
		}
		lines = append(lines, text)
	}
	return lines
}

// TestThePassVacuumsTheWornMeaningPartitions: a pass leaves the partitions that had a vacuum 19 hours
// ago. After 21 hours it vacuums those with 150 dead rows and their graphs, the smaller one first, and
// leaves the one with 149 and, until its lock is free, one that another session holds. A partition
// with no vacuum on record gets one at once.
func TestThePassVacuumsTheWornMeaningPartitions(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	const worn, few, locked, unknown = "meaning_vectors_p_a_worn", "meaning_vectors_p_few", "meaning_vectors_p_z_locked", "meaning_vectors_p_unknown"
	partitions := newWornPartitions(t, db)
	for partition, rows := range map[string]int{worn: 900, few: 200, locked: 200, unknown: 200} {
		partitions.make(partition, rows)
	}
	for _, partition := range []string{"meaning_vectors_default", worn, few, locked, unknown} {
		partitions.exec(`vacuum public.` + partition)
	}
	partitions.remove(worn, 150)
	partitions.remove(few, 149)
	partitions.remove(locked, 150)
	partitions.remove(unknown, 150)
	partitions.exec(`select pg_stat_reset_single_table_counters('public.` + unknown + `'::regclass)`)

	pass := func(when string, ahead time.Duration, want ...string) {
		t.Helper()
		var output logtest.Buffer
		w := Worker{Pool: db.Pool, Threshold: math.MaxInt64, Logger: slog.New(slog.NewTextHandler(&output, nil)), ahead: ahead}
		w.Pass(ctx)
		if got := cleanings(output.String()); !slices.Equal(got, want) {
			t.Fatalf("%s the pass vacuumed %q, want %q:\n%s", when, got, want, output.String())
		}
	}
	pass("19 hours after their vacuums", 19*time.Hour, "public."+unknown+" done 1")
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table public.`+locked+` in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	pass("21 hours after them, with one partition locked", 21*time.Hour, "public."+locked+" lock_not_taken", "public."+worn+" done 1")
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	pass("with the lock free", 21*time.Hour, "public."+locked+" done 1")
	pass("with no worn partition left", 21*time.Hour)
}

// TestAPassFreezesAMeaningPartitionWithItsGraph: one vacuum freezes a partition whose freeze is due
// and cleans its graph, whatever its counts say. A pass that cannot end that vacuum leaves the
// partition as due as it was, so the next pass takes it.
func TestAPassFreezesAMeaningPartitionWithItsGraph(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	const due = "meaning_vectors_p_due"
	partitions := newWornPartitions(t, db)
	partitions.make(due, 50)
	partitions.exec(`vacuum public.` + due)
	partitions.remove(due, 10)
	var deleted string // a transaction later than every one that wrote the partition
	if err := db.Pool.QueryRow(ctx, `select pg_current_xact_id()::xid::text`).Scan(&deleted); err != nil {
		t.Fatal(err)
	}
	frozen := func() (frozen bool) {
		t.Helper()
		if err := db.Pool.QueryRow(ctx, `select age(relfrozenxid) <= age($1::text::xid) from pg_class where oid = $2::text::regclass`,
			deleted, "public."+due).Scan(&frozen); err != nil {
			t.Fatal(err)
		}
		return frozen
	}
	pass := func(when, want string) {
		t.Helper()
		var output logtest.Buffer
		w := Worker{Pool: db.Pool, Threshold: 1, Logger: slog.New(slog.NewTextHandler(&output, nil))}
		w.Pass(ctx)
		if got := cleanings(output.String()); !slices.Contains(got, "public."+due+want) {
			t.Fatalf("%s the pass vacuumed %q, want %s%s:\n%s", when, got, due, want, output.String())
		}
		for _, line := range dispatchlog.ServerLinesEitherForm(output.String()) {
			if table, _ := line.Field("table"); line.Message == "dispatch: HNSW freeze" && table == "public."+due {
				t.Fatalf("%s the pass also froze the partition without its graph:\n%s", when, output.String())
			}
		}
	}
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table public.`+due+` in share update exclusive mode`); err != nil {
		t.Fatal(err)
	}
	pass("with the partition locked", " lock_not_taken freeze")
	if frozen() {
		t.Fatal("control: the partition counts as frozen after a pass that left it")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	pass("with the lock free", " done 1 freeze")
	if !frozen() {
		t.Fatal("the vacuum left rows of the partition unfrozen")
	}
}

// TestTheMeaningGraphVacuumPausesAsAnAutovacuumDoes reads the cost settings of the session at the
// moment of its first VACUUM.
func TestTheMeaningGraphVacuumPausesAsAnAutovacuumDoes(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	conn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	read := func() (delay, limit, automatic string) {
		t.Helper()
		if err := conn.QueryRow(ctx, `select current_setting('vacuum_cost_delay'), current_setting('vacuum_cost_limit'),
			current_setting('autovacuum_vacuum_cost_delay')`).Scan(&delay, &limit, &automatic); err != nil {
			t.Fatal(err)
		}
		return delay, limit, automatic
	}
	manual, own, automatic := read()
	if manual == automatic {
		t.Fatalf("control: this server gives a manual VACUUM and an autovacuum the same pause, %s", manual)
	}
	var delay, limit string
	(&Worker{}).cleanMeaningGraphs(ctx, conn, nil, func(string, table) (string, bool, error) {
		delay, limit, _ = read()
		return "", true, nil
	})
	if delay != automatic || limit != own {
		t.Errorf("the step's VACUUMs pause %q at a cost of %q, want an autovacuum's %s and %s", delay, limit, automatic, own)
	}
}

// TestAVacuumOfThePassGivesWayToAMigration: a migration that needs the lock of a heap ends the pass's
// VACUUM of it, and the next pass vacuums the heap. The VACUUM has the heap's lock and waits for the lock
// of one of its indexes, which another session holds, so it cannot end by itself.
func TestAVacuumOfThePassGivesWayToAMigration(t *testing.T) {
	t.Parallel()
	for _, heap := range []struct{ what, name, message string }{
		{"a partition of meaning_vectors", "meaning_vectors_p_way", "dispatch: meaning graph vacuum"},
		{"another heap", "freeze_gives_way", "dispatch: HNSW freeze"},
	} {
		t.Run(heap.what, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			db := storetest.Open(t)
			fixture := newWornPartitions(t, db)
			if strings.HasPrefix(heap.name, "meaning_vectors_") {
				fixture.make(heap.name, 20)
			} else {
				fixture.exec(`create table public.` + heap.name + ` (embedding public.vector(3))`)
				fixture.exec(`insert into public.` + heap.name + ` select array[i, 1, 1]::public.vector(3) from generate_series(1, 20) i`)
				fixture.exec(`create index on public.` + heap.name + ` using hnsw (embedding public.vector_l2_ops)`)
			}
			pass := func() (ended <-chan string) {
				outcomes := make(chan string, 1)
				go func() {
					var output logtest.Buffer
					w := Worker{Pool: db.Pool, Threshold: 1, LockWait: time.Hour, Logger: slog.New(slog.NewTextHandler(&output, nil))}
					w.Pass(ctx)
					var found []string
					for _, line := range dispatchlog.ServerLinesEitherForm(output.String()) {
						if table, _ := line.Field("table"); line.Message == heap.message && table == "public."+heap.name {
							outcome, _ := line.Field("outcome")
							found = append(found, outcome)
						}
					}
					outcomes <- strings.Join(found, " ")
				}()
				return outcomes
			}
			holder, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if err := storetest.LetSitIdle(ctx, holder); err != nil {
				t.Fatal(err)
			}
			var index string
			if err := holder.QueryRow(ctx, `select min(indexrelid::regclass::text) from pg_index where indrelid = $1::text::regclass`, "public."+heap.name).Scan(&index); err != nil {
				t.Fatal(err)
			}
			// It changes nothing, and has the index's lock alone until the transaction ends.
			if _, err := holder.Exec(ctx, `alter index `+index+` set tablespace pg_default`); err != nil {
				t.Fatal(err)
			}
			ended := pass()
			testwait.UntilBeforeAnswer(t, "the VACUUM to wait for the index", "the pass", ended, func() (waits, holds bool) {
				if err := db.Pool.QueryRow(ctx, `select exists (select from pg_locks w join pg_locks h using (pid)
					where w.relation = $1::text::regclass and not w.granted and h.relation = $2::text::regclass and h.granted)`,
					index, "public."+heap.name).Scan(&waits); err != nil {
					t.Fatal(err)
				}
				return waits, waits
			})

			migration := pgmigrate.Migration{Version: 29991231000999, Name: "29991231000999_gives_way.up.sql",
				SQL: `comment on table public.` + heap.name + ` is 'the migration went on'`}
			applied, err := db.MigrateLoaded(ctx, func() ([]pgmigrate.Migration, error) {
				set, err := store.EmbeddedMigrations()
				return append(set, migration), err
			}, pgmigrate.Through(math.MaxInt))
			if err != nil || !slices.Equal(applied, []int{migration.Version}) {
				t.Fatalf("beside the VACUUM the run applied %v (%v), want the migration", applied, err)
			}
			if got := testwait.Receive(t, "the pass whose VACUUM gave way", ended); got != "gave_way" {
				t.Fatalf("the pass logged the outcomes %q, want gave_way", got)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if got := testwait.Receive(t, "the next pass", pass()); got != "done" {
				t.Fatalf("the next pass logged the outcomes %q, want done", got)
			}
		})
	}
}
