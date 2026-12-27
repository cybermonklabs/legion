package main

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const refusalBound = 8 * time.Second

func newHeldControls(t *testing.T) *controls {
	t.Helper()
	k, _ := testChecker(t)
	base := migrationSet(map[string]string{"1_held.up.sql": `
		create table document_blocks (id bigint primary key, body text);
		create table later_table (id bigint primary key);
		create table source (id bigint primary key);
		create view dependent as select id from source;
	`})
	ch := fixtureChange(t, base, map[string]string{"2_unused.up.sql": "select 1;\n"})
	prefixes, err := k.buildPrefixes(judgingContext(t), ch, []int{0})
	if err != nil {
		t.Fatal(err)
	}
	return &controls{checker: k, base: base, snapshot: prefixes[0]}
}

func (c *controls) named(t *testing.T, file, sql string) target {
	t.Helper()
	ch := fixtureChange(t, c.base, map[string]string{file: sql})
	set, through, err := ch.prefix(1)
	if err != nil {
		t.Fatal(err)
	}
	return target{migration: ch.added[0], set: set, before: ch.baseMigrations, through: through}
}

func (c *controls) judgeUnder(ctx context.Context, t *testing.T, migration target, relation string, after time.Duration) (report, tableFact) {
	t.Helper()
	var facts migrationFacts
	var held savedRelation
	err := c.checker.onCopy(ctx, c.snapshot, func(copied *cluster) error {
		var catalog savedCatalog
		var err error
		facts, catalog, err = capture(ctx, copied, migration)
		for _, saved := range catalog.relations {
			if saved.name() == relation {
				held = saved
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	fact, _, err := c.checker.underSessions(ctx, c.snapshot, migration, held, facts.LockTimeout, after, true)
	if err != nil {
		facts.Missing = append(facts.Missing, err.Error())
	}
	facts.Tables = []tableFact{fact}
	got := judge(facts)
	t.Logf("report:\n%s", reportText(got))
	return got, fact
}

func TestHeldNowaitControls(t *testing.T) {
	c := newHeldControls(t)
	const (
		nowait    = "lock table document_blocks in access exclusive mode nowait;\n"
		addColumn = "alter table document_blocks add column position integer;\n"
	)
	for _, row := range []struct{ name, file, sql, want string }{
		{"refused_in_the_migrations_sql", "20261207110000_refused.up.sql", underBounds + nowait + addColumn, passing},
		{"refused_in_the_stores_lock_before_the_sql", documentBlockPositionMigration, underBounds + addColumn, "PASS INCOMPLETE PASS PASS PASS"},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(judgingContext(t), refusalBound)
			defer cancel()
			migration := c.named(t, row.file, row.sql)
			got, err := c.checker.judge(ctx, c.snapshot, migration)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("report:\n%s", reportText(got))
			if ctx.Err() != nil {
				t.Fatalf("the migration was not judged within %s: its held run went on past a refusal that came at once", refusalBound)
			}
			if got.summary() != row.want || got.passed() != (row.want == passing) || len(got.Facts.Missing) != 0 {
				t.Errorf("one-table statement-bound reader-wait writer-bound hold = %s, passed %t, missing %q; want %s and nothing missing",
					got.summary(), got.passed(), got.Facts.Missing, row.want)
			}
			if len(got.Facts.Tables) != 1 {
				t.Fatalf("the sessions held %+v, want document_blocks alone", got.Facts.Tables)
			}
			table := got.Facts.Tables[0]
			if table.Completed || len(table.Readers) != 2 || len(table.Writers) != 2 || len(table.Holds) != 1 {
				t.Fatalf("the runs showed %+v, want a reader and a writer beside the refusal and under the lock, and one hold", table)
			}
			for _, p := range []probeFact{table.Readers[1], table.Writers[1]} {
				if p.Phase != phaseGranted || !p.Blocked {
					t.Errorf("a new session under the granted lock is %+v, want one that PostgreSQL showed waiting for the migration", p)
				}
			}

			err = c.checker.onCopy(ctx, c.snapshot, func(copied *cluster) error {
				fact, _, err := queuedRun(ctx, copied, migration, table.Relation, got.Facts.LockTimeout, holdStatements(table.Relation))
				if err != nil {
					return err
				}
				if fact.Completed {
					t.Error("the refused attempt counts as a migration that finished under the sessions")
				}
				var readErr error
				testwait.Eventually(t, "the sessions of the runner, the holders and the probes to end", func() bool {
					var sessions int
					readErr = copied.admin.QueryRow(ctx, `select count(*) from pg_stat_activity
						where backend_type = 'client backend' and pid <> pg_backend_pid()`).Scan(&sessions)
					return readErr != nil || sessions == 0
				})
				if readErr != nil {
					return readErr
				}
				return verifyRecorded(ctx, copied.admin, migration.before)
			})
			if err != nil {
				t.Error(err)
			}
		})
	}

	t.Run("a_later_statement_queues_for_five_seconds", func(t *testing.T) {
		migration := c.named(t, "20261207110000_later.up.sql", nowait+"lock table later_table in access exclusive mode;\n")
		got, table := c.judgeUnder(judgingContext(t), t, migration, "public.later_table", 0)
		if len(got.Facts.Missing) != 0 || statusOf(t, got, ruleWriterBound) != statusFail {
			t.Errorf("writer-bound = %s, missing %q; want %s and nothing missing", statusOf(t, got, ruleWriterBound), got.Facts.Missing, statusFail)
		}
		if len(table.Readers) == 0 || len(table.Writers) == 0 {
			t.Fatalf("the runs showed %+v, want a reader and a writer behind the queued request", table)
		}
		writer := table.Writers[0]
		if writer.Phase != phaseQueued || !writer.Blocked || !writer.TimedOut || writer.Request.OID != table.Relation.OID {
			t.Errorf("the new writer is %+v, want one that gave up behind the request that queued on later_table, oid %d", writer, table.Relation.OID)
		}
		if reader := table.Readers[0]; reader.Phase != phaseQueued || !reader.Blocked || reader.Waited < 4*time.Second || reader.Request.OID != table.Relation.OID {
			t.Errorf("the new reader is %+v, want one that met a request which queued for five seconds", reader)
		}
	})

	t.Run("an_unknown_fast_error_is_incomplete", func(t *testing.T) {
		migration := c.named(t, "20261207110000_unknown.up.sql", under500+`
			select 1 / case when exists (select from pg_locks where granted and mode = 'RowExclusiveLock'
				and relation = 'document_blocks'::regclass and pid <> pg_backend_pid()) then 0 else 1 end;
			`+nowait)
		got, table := c.judgeUnder(judgingContext(t), t, migration, "public.document_blocks", 0)
		if len(got.Facts.Missing) == 0 || got.passed() || statusOf(t, got, ruleReaderWait) != statusIncomplete {
			t.Errorf("reader-wait = %s, passed %t, missing %q; want %s and a reason", statusOf(t, got, ruleReaderWait), got.passed(), got.Facts.Missing, statusIncomplete)
		}
		if len(table.Readers) != 0 || len(table.Writers) != 0 {
			t.Errorf("a migration that failed before its lock request has the observations %+v, want none", table)
		}
	})
}
