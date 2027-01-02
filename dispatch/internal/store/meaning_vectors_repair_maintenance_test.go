package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/internal/testkit/testpg/testdb"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

func TestVacuumsAndConcurrentIndexBuildsHoldNoRepair(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	comment, _ := commentWithAWindow(t, db, "1")
	execFixture(t, ctx, db, "make the commands' tables", `
		create table public.repair_gate_lock (id integer);
		create function public.repair_gate_wait(id integer) returns integer
		  language plpgsql immutable parallel safe
		  as $$ begin perform 1 from public.repair_gate_lock limit 1; return id; end $$;
		create table public.repair_gate_vacuum (id integer) with (autovacuum_enabled = false);
		insert into public.repair_gate_vacuum select generate_series(1, 100);
		create table public.repair_gate_vacuum_xid as select pg_current_xact_id() as xid;
		create table public.repair_gate_build (id integer);
		create table public.repair_gate_reindex (id integer);
		create index repair_gate_reindex_id on public.repair_gate_reindex (id);
		create table public.repair_gate_parallel (id integer, pad text) with (fillfactor = 10, parallel_workers = 1, autovacuum_enabled = false);
		insert into public.repair_gate_parallel select g, repeat('x', 1000) from generate_series(1, 200) g;
		create table public.repair_gate_written (id integer);
		create table public.repair_gate_plain (id integer);
		insert into public.repair_gate_plain values (1);
		create index repair_gate_plain_kept on public.repair_gate_plain (public.repair_gate_wait(id))`)
	execFixture(t, ctx, db, "make the concurrent drop's index", `create index repair_gate_drop on public.repair_gate_build (id)`)
	other := testdb.OtherLogin(t, db.Pool.Config().ConnConfig)
	execFixture(t, ctx, db, "let the other login read, write and lock the commands' tables", `grant all on all tables in schema public to `+other.Config().User)
	command, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect as the dispatch login: %v", err)
	}
	t.Cleanup(func() { _ = command.Close(context.Background()) })
	if _, err := command.Exec(ctx, `set max_parallel_maintenance_workers = 1`); err != nil {
		t.Fatal(err)
	}
	var pid int32
	if err := command.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	queued := func(t *testing.T) bool {
		return repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`) != 0
	}
	pass := func(t *testing.T, what string) {
		t.Helper()
		if what != "" {
			execFixture(t, ctx, db, what, `insert into meaning_vectors_owner_repairs (kind, owner_id, queued_at)
				values ('comment_block', 'comment/' || $1, clock_timestamp() - interval '11 minutes')`, comment)
		}
		if _, err := RepairMeaningVectorOwners(ctx, db.Pool, MeaningVectorOwnerRepairBatch); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name, hold, run, waits string
		application            string
		settled                string
		holds                  bool
	}{
		{
			name: "a VACUUM waiting on another login's buffer pin",
			hold: `declare pinned cursor for select * from public.repair_gate_vacuum; fetch 1 from pinned`,
			run:  `vacuum (freeze, index_cleanup off) public.repair_gate_vacuum`,
			waits: `exists (select from pg_stat_progress_vacuum where pid = $1)
				and exists (select from pg_stat_activity where pid = $1 and wait_event_type = 'BufferPin')`,
			settled: `pg_snapshot_xmin(pg_current_snapshot()) > (select xid from public.repair_gate_vacuum_xid)
				and not exists (select from pg_stat_activity where pid <> pg_backend_pid() and datname = current_database()
					and age(backend_xmin) >= (select age(xid::xid) from public.repair_gate_vacuum_xid))`,
		},
		{
			name: "a CREATE INDEX CONCURRENTLY waiting on another login's writer",
			hold: `insert into public.repair_gate_build values (1)`,
			run:  `create index concurrently repair_gate_build_id on public.repair_gate_build (id)`,
			waits: `exists (select from pg_stat_progress_create_index
				where pid = $1 and command = 'CREATE INDEX CONCURRENTLY' and phase = 'waiting for writers before build')`,
		},
		{
			name: "a REINDEX INDEX CONCURRENTLY waiting on another login's writer",
			hold: `insert into public.repair_gate_reindex values (1)`,
			run:  `reindex index concurrently public.repair_gate_reindex_id`,
			waits: `exists (select from pg_stat_progress_create_index
				where pid = $1 and command = 'REINDEX CONCURRENTLY' and phase = 'waiting for writers before build')`,
		},
		{
			name: "a CREATE INDEX CONCURRENTLY whose parallel worker waits on another login's lock",
			hold: `lock table public.repair_gate_lock in access exclusive mode`,
			run:  `create index concurrently repair_gate_parallel_wait on public.repair_gate_parallel (public.repair_gate_wait(id))`,
			waits: `exists (select from pg_stat_progress_create_index where pid = $1 and command = 'CREATE INDEX CONCURRENTLY')
				and exists (select from pg_stat_activity where leader_pid = $1 and ` + lockwaittest.Waiting + `)`,
		},
		{
			name:        "a named concurrent index drop waiting for a reader",
			application: IndexBuildApplication,
			hold:        `select * from public.repair_gate_build`,
			run:         `drop index concurrently public.repair_gate_drop`,
			waits:       `exists (select from pg_stat_activity where pid = $1 and ` + lockwaittest.Waiting + `)`,
		},
		{
			name:        "a named ANALYZE sampling an expression index",
			application: IndexBuildApplication,
			hold:        `lock table public.repair_gate_lock in access exclusive mode`,
			run:         `begin; analyze public.repair_gate_plain`,
			waits:       `exists (select from pg_stat_activity where pid = $1 and ` + lockwaittest.Waiting + `)`,
		},
		{
			name: "control: a CREATE INDEX in a transaction that wrote a row",
			hold: `lock table public.repair_gate_lock in access exclusive mode`,
			run: `begin; insert into public.repair_gate_written values (1);
				create index repair_gate_plain_wait on public.repair_gate_plain (public.repair_gate_wait(id))`,
			waits: `exists (select from pg_stat_progress_create_index where pid = $1 and command = 'CREATE INDEX')
				and exists (select from pg_stat_activity where pid = $1 and ` + lockwaittest.Waiting + `)`,
			holds: true,
		},
		{
			name: "control: a REINDEX in a transaction that wrote a row",
			hold: `lock table public.repair_gate_lock in access exclusive mode`,
			run: `begin; insert into public.repair_gate_written values (2);
				reindex index public.repair_gate_plain_kept`,
			waits: `exists (select from pg_stat_progress_create_index where pid = $1 and command = 'REINDEX')
				and exists (select from pg_stat_activity where pid = $1 and ` + lockwaittest.Waiting + `)`,
			holds: true,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			execFixture(t, ctx, db, "start with no repair queued", `delete from meaning_vectors_owner_repairs`)
			if _, err := command.Exec(ctx, `select set_config('application_name', $1, false)`, c.application); err != nil {
				t.Fatal(err)
			}
			if c.settled != "" {
				testwait.Until(t, "no transaction older than the command's rows to run, and no older snapshot in the database", func() (string, bool) {
					var settled bool
					var oldest string
					if err := db.Pool.QueryRow(ctx, `select `+c.settled+`, pg_snapshot_xmin(pg_current_snapshot())::text || ', the snapshots: ' ||
						coalesce((select string_agg(format('%s %s', backend_type, backend_xmin), '; ') from pg_stat_activity
							where pid <> pg_backend_pid() and datname = current_database() and backend_xmin is not null), 'none')`).Scan(&settled, &oldest); err != nil {
						t.Fatal(err)
					}
					return "the oldest running transaction is " + oldest, settled
				})
			}
			hold, err := other.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var ran error
			finished := make(chan struct{})
			defer func() {
				_ = hold.Rollback(ctx)
				<-finished
				_, _ = command.Exec(ctx, `rollback`)
			}()
			if _, err := hold.Exec(ctx, c.hold); err != nil {
				close(finished)
				t.Fatalf("the other login's hold: %v", err)
			}
			go func() {
				defer close(finished)
				_, ran = command.Exec(ctx, c.run)
			}()
			waiting := func() bool {
				t.Helper()
				var w bool
				if err := db.Pool.QueryRow(ctx, `select `+c.waits, pid).Scan(&w); err != nil {
					t.Fatal(err)
				}
				return w
			}
			untilWaiting := func(when string) {
				t.Helper()
				testwait.Until(t, "the command to wait on the other login "+when, func() (string, bool) {
					select {
					case <-finished:
						t.Fatalf("the command ended, and did not wait on the other login %s: %v", when, ran)
					default:
					}
					if waiting() {
						return "waiting", true
					}
					var seen string
					if err := db.Pool.QueryRow(ctx, `select coalesce(string_agg(format('%s %s %s/%s', pid, backend_type, wait_event_type, wait_event), '; '), 'none')
						from pg_stat_activity where pid = $1 or leader_pid = $1`, pid).Scan(&seen); err != nil {
						t.Fatal(err)
					}
					return "its backend and workers: " + seen, false
				})
			}
			untilWaiting("before the pass")
			pass(t, "queue a repair while the command waits")
			var hasXID bool
			if err := db.Pool.QueryRow(ctx, `select backend_xid is not null from pg_stat_activity where pid = $1`, pid).Scan(&hasXID); err != nil {
				t.Fatal(err)
			}
			t.Logf("maintenance command has assigned xid: %t", hasXID)
			untilWaiting("after the pass")
			if c.holds {
				if !queued(t) {
					t.Error("a repair observed after the command's transaction began was claimed while it stayed open")
				}
			} else {
				if queued(t) {
					t.Error("a repair observed while the command ran is still queued: its backend held it")
				}
				older, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = older.Rollback(ctx) }()
				pass(t, "queue a repair after an ordinary transaction began")
				if !queued(t) {
					t.Error("control: a repair observed after an ordinary transaction of the dispatch login began was claimed while that transaction stayed open")
				}
				untilWaiting("after the control's pass")
				if err := older.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				pass(t, "")
				if queued(t) {
					t.Error("control: once the ordinary transaction ended the repair is still queued")
				}
			}
			if err := hold.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			<-finished
			if ran != nil {
				t.Fatalf("the command once the other login let go: %v", ran)
			}
			if c.holds {
				if _, err := command.Exec(ctx, `rollback`); err != nil {
					t.Fatal(err)
				}
				pass(t, "")
				if queued(t) {
					t.Error("once the command's transaction ended its repair is still queued")
				}
			}
		})
	}
}

func commentWithAWindow(t *testing.T, db *Store, first string) (comment, window string) {
	t.Helper()
	ctx := context.Background()
	if err := db.Pool.QueryRow(ctx, `insert into comments (issue_key, author, body) values ('LABL-1', '{"kind":"user","id":"alice"}', 'A remark.') returning id::text`).Scan(&comment); err != nil {
		t.Fatal(err)
	}
	window = "comment/" + comment + "#b1"
	execFixture(t, ctx, db, "take away the windows the comment's triggers owed", `delete from embeddings where kind = 'comment_block'`)
	execFixture(t, ctx, db, "embed the comment's window", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('comment_block', $1, 'text', 'h', 'h', ('[`+first+`,' || array_to_string(array_fill(0::real, array[1535]), ',') || ']')::vector, 'model', now())`, window)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "forget the fixture's repairs", `delete from meaning_vectors_owner_repairs`)
	return comment, window
}

func TestMeaningVectorRepairWaitsForWritersButNotMaintenanceIdentities(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "make the named writer's table", `create table repair_named_writes (id integer)`)
	for _, application := range []string{IndexBuildApplication, SearchBM25BuildApplication, SearchIndexStepApplicationName, MeaningVectorPassApplicationName, MaintenanceApplicationPrefix + "other", "dispatch-writer"} {
		t.Run(application, func(t *testing.T) {
			t.Run("writing", func(t *testing.T) {
				open, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = open.Rollback(context.Background()) }()
				if _, err := open.Exec(ctx, `select set_config('application_name', $1, true)`, application); err != nil {
					t.Fatal(err)
				}
				readerSQL(t, open, `insert into repair_named_writes values (1)`)
				execFixture(t, ctx, db, "queue after a named transaction wrote", `insert into meaning_vectors_owner_repairs (kind, owner_id) values ('issue', 'missing')`)
				repairRun(t, db, MeaningVectorOwnerRepairBatch, 0)
				if err := open.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				finishRepairs(t, ctx, db)
			})
			open, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = open.Rollback(context.Background()) }()
			if _, err := open.Exec(ctx, `select set_config('application_name', $1, true)`, application); err != nil {
				t.Fatal(err)
			}
			execFixture(t, ctx, db, "queue after the transaction began", `insert into meaning_vectors_owner_repairs (kind, owner_id) values ('issue', 'missing')`)
			repaired, err := RepairMeaningVectorOwners(ctx, db.Pool, MeaningVectorOwnerRepairBatch)
			want := 1
			if application == "dispatch-writer" {
				want = 0
			}
			if err != nil || repaired != want {
				t.Errorf("with %q open: repaired %d, error %v; want %d", application, repaired, err, want)
			}
			if left := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`); left != 1-want {
				t.Errorf("with %q open: %d repairs remain, want %d", application, left, 1-want)
			}
			if err := open.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			finishRepairs(t, ctx, db)
		})
	}
}

// TestMaintenanceCountsNowhereInTheReadOfOpenWriters: a claim reads three things of the open transactions: the oldest start
// with its session, which the warning names, its own bound, and the transactions whose start is hidden. Beside an
// ordinary transaction, an older one of a maintenance session changes none of the three. The view stands in for
// PostgreSQL's own only to hide a start, because PostgreSQL hides one of the claim's own login for a moment alone.
func TestMaintenanceCountsNowhereInTheReadOfOpenWriters(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "list each session as the marks say", `
		create table public.marked_sessions (pid integer, command text, hides boolean);
		create view public.pg_stat_progress_vacuum as select pid from public.marked_sessions where command = 'VACUUM';
		create view public.pg_stat_progress_create_index as select pid, command from public.marked_sessions where command <> 'VACUUM';
		create view public.pg_stat_activity as
			select a.datid, a.datname, a.pid, a.leader_pid, a.usesysid, a.usename, a.application_name, a.backend_xid, a.state,
				case when a.pid not in (select pid from public.marked_sessions where hides) then a.xact_start end as xact_start
			from pg_catalog.pg_stat_activity a`)
	config := db.Pool.Config()
	config.ConnConfig.RuntimeParams["search_path"] = "public, pg_catalog"
	reader, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	type read struct {
		oldest, bound time.Time
		pid           int32
		hidden        []string
	}
	look := func(t *testing.T) (seen read) {
		t.Helper()
		if err := reader.QueryRow(ctx, meaningVectorOpenWritersQuery, nil, nil).Scan(&seen.oldest, &seen.bound, &seen.hidden, &seen.pid); err != nil {
			t.Fatalf("read the open transactions: %v", err)
		}
		return seen
	}
	begin := func(t *testing.T, application string) (pid int32, start time.Time) {
		t.Helper()
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
		if err := tx.QueryRow(ctx, `select pg_backend_pid(), now() from set_config('application_name', $1, true)`, application).Scan(&pid, &start); err != nil {
			t.Fatal(err)
		}
		return pid, start
	}
	for _, session := range []struct {
		name, application, command string
		counts                     bool
	}{
		{name: "an index build's session", application: IndexBuildApplication},
		{name: "a bm25 index build's session", application: SearchBM25BuildApplication},
		{name: "a step of the search index compaction", application: SearchIndexStepApplicationName},
		{name: "a VACUUM", command: "VACUUM"},
		{name: "a CREATE INDEX CONCURRENTLY", command: "CREATE INDEX CONCURRENTLY"},
		{name: "a REINDEX CONCURRENTLY", command: "REINDEX CONCURRENTLY"},
		{name: "control: a CREATE INDEX", command: "CREATE INDEX", counts: true},
		{name: "control: an ordinary session", counts: true},
	} {
		t.Run(session.name, func(t *testing.T) {
			older, olderStart := begin(t, session.application)
			writer, writerStart := begin(t, "")
			execFixture(t, ctx, db, "mark the older session", `insert into public.marked_sessions values ($1, nullif($2, ''), false)`, older, session.command)
			t.Cleanup(func() {
				execFixture(t, context.WithoutCancel(ctx), db, "forget the mark", `delete from public.marked_sessions`)
			})
			pid, start := writer, writerStart
			if session.counts {
				pid, start = older, olderStart
			}
			seen := look(t)
			if seen.pid != pid || !seen.oldest.Equal(start) {
				t.Errorf("the oldest start is %v of session %d, want %v of session %d", seen.oldest, seen.pid, start, pid)
			}
			if !seen.bound.Equal(start) {
				t.Errorf("the claim's bound is %v, want %v", seen.bound, start)
			}
			if len(seen.hidden) != 0 {
				t.Errorf("the starts of %q are hidden, want none", seen.hidden)
			}
			execFixture(t, ctx, db, "hide the start of the older session", `update public.marked_sessions set hides = true`)
			if hidden := look(t).hidden; (len(hidden) != 0) != session.counts {
				t.Errorf("with its start hidden the read holds the transactions %q back, want it held = %t", hidden, session.counts)
			}
		})
	}
}
