package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

type controls struct {
	checker  *checker
	base     fstest.MapFS
	snapshot string
}

func newControls(t *testing.T) *controls {
	t.Helper()
	k, _ := testChecker(t)
	base := migrationSet(map[string]string{"1_controls.up.sql": `
		create table messages (id bigint primary key, body text);
		create table control_a (id bigint primary key, note text);
		alter table control_a add constraint control_a_id_positive check (id > 0) not valid;
		create table control_b (id bigint primary key, note text);
		create index control_b_note on control_b (note);
		create table control_parted (id bigint, note text) partition by range (id);
		create table control_parted_1 partition of control_parted for values from (0) to (1000);
		insert into messages (id) select generate_series(1, 100);
		insert into control_a (id) select generate_series(1, 100);
		insert into control_b (id) select generate_series(1, 100);
		create materialized view control_refresh as select generate_series(1, 10)::bigint as id, 'seed'::text as note;
	`})
	ch := fixtureChange(t, base, map[string]string{"2_unused.up.sql": "select 1;\n"})
	prefixes, err := k.buildPrefixes(judgingContext(t), ch, []int{0})
	if err != nil {
		t.Fatal(err)
	}
	return &controls{checker: k, base: base, snapshot: prefixes[0]}
}

func (c *controls) target(t *testing.T, sql string) target {
	t.Helper()
	ch := fixtureChange(t, c.base, map[string]string{"20261207110000_control.up.sql": sql})
	set, through, err := ch.prefix(1)
	if err != nil {
		t.Fatal(err)
	}
	return target{migration: ch.added[0], set: set, before: ch.baseMigrations, through: through}
}

func (c *controls) judge(ctx context.Context, t *testing.T, sql string) report {
	t.Helper()
	got, err := c.checker.judge(ctx, c.snapshot, c.target(t, sql))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func reportText(r report) string {
	var out strings.Builder
	r.write(&out)
	return out.String()
}

const (
	under250    = "set local lock_timeout = '250ms';\n"
	under500    = "set local lock_timeout = '500ms';\n"
	under1s     = "set local statement_timeout = '1s';\n"
	underBounds = under500 + under1s
	passing     = "PASS PASS PASS PASS PASS"
)

// TestLockAndWaitControls holds each row to its five verdicts, and to the one phase, if any, in
// which a new writer gave up: a static bound that fails must not stand in for a wait that does.
func TestLockAndWaitControls(t *testing.T) {
	c := newControls(t)
	for _, row := range []struct {
		name, sql, want, names, slowWriter string
	}{
		{"one_existing_and_one_new_table",
			underBounds + "create table control_new (id bigint);\nlock table control_new in access exclusive mode;\nlock table control_a in share row exclusive mode;\n",
			passing, "table=public.control_a", ""},
		{"two_existing_tables",
			under250 + under1s + "lock table control_a in share mode;\nlock table control_b in share mode;\n",
			"FAIL PASS PASS PASS PASS", "rule=one-table", ""},
		{"writes_to_two_tables_under_the_runners_own_bound",
			"update control_a set note = 'a';\nupdate control_b set note = 'b';\n",
			passing, "lock-bound=5000ms", ""},
		{"access_exclusive_under_both_bounds",
			underBounds + "alter table control_a add column added text;\n",
			passing, accessExclusive, ""},
		{"access_exclusive_under_default_statement_bound",
			under500 + "alter table messages add column added text;\n",
			"PASS FAIL PASS PASS PASS", "rule=statement-bound", ""},
		{"statement_timeout_zero_fails",
			under500 + "set local statement_timeout = 0;\nalter table control_a add column added text;\n",
			"PASS FAIL PASS PASS PASS", "rule=statement-bound", ""},
		{"a_120s_validate_constraint",
			"set local statement_timeout = '120s';\nalter table control_a validate constraint control_a_id_positive;\n",
			passing, shareUpdateExclusive, ""},
		{"a_write_under_default_statement_bound",
			"update messages set body = 'filled';\n",
			passing, rowExclusive, ""},
		{"a_600ms_request_that_blocks_writers",
			"set local lock_timeout = '600ms';\n" + under1s + "lock table control_a in share row exclusive mode;\n",
			"PASS PASS PASS FAIL PASS", "lock-bound=600ms", phaseQueued},
		{"a_600ms_read",
			"set local lock_timeout = '600ms';\nselect count(*) from control_a;\n",
			passing, "lock-bound=600ms", ""},
		{"a_700ms_hold_past_a_150ms_requests_reader",
			"set local lock_timeout = '150ms';\n" + under1s + "lock table control_a in access exclusive mode;\nselect pg_sleep(0.7);\n",
			"PASS PASS FAIL FAIL FAIL", "rule=reader-wait", phaseGranted},
		{"a_700ms_hold_within_a_400ms_requests_reader",
			"set local lock_timeout = '400ms';\n" + under1s + "lock table control_a in access exclusive mode;\nselect pg_sleep(0.7);\n",
			"PASS PASS PASS FAIL FAIL", "rule=hold", phaseGranted},
		{"a_700ms_hold_that_lets_readers_through",
			underBounds + "lock table control_a in share row exclusive mode;\nselect pg_sleep(0.7);\n",
			"PASS PASS PASS FAIL FAIL", "rule=writer-bound", phaseGranted},
		{"a_long_run_before_a_short_hold",
			underBounds + "select pg_sleep(0.6);\nlock table control_a in share row exclusive mode;\n",
			"PASS PASS PASS PASS INCOMPLETE", "rule=hold", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := c.judge(judgingContext(t), t, row.sql)
			text := reportText(got)
			t.Logf("report:\n%s", text)
			if summary := got.summary(); summary != row.want || got.passed() != (row.want == passing) {
				t.Errorf("one-table statement-bound reader-wait writer-bound hold = %s, passed %t; want %s", summary, got.passed(), row.want)
			}
			if !strings.Contains(text, row.names) {
				t.Errorf("the report does not name %q", row.names)
			}
			slow := ""
			for _, table := range got.Facts.Tables {
				for _, writer := range table.Writers {
					if writer.TimedOut {
						slow += writer.Phase
					}
				}
			}
			if slow != row.slowWriter {
				t.Errorf("a new writer gave up in the phase %q, want %q", slow, row.slowWriter)
			}
		})
	}
}

func TestAWaitIsNoPartOfTheHoldAfterIt(t *testing.T) {
	c := newControls(t)
	ctx := judgingContext(t)
	const sql = underBounds + "lock table control_a in access exclusive mode;\nselect pg_sleep(0.2);\n"
	unheld := c.judge(ctx, t, sql)
	if len(unheld.Facts.Tables) != 1 {
		t.Fatalf("the migration touched %d tables, want control_a alone:\n%s", len(unheld.Facts.Tables), reportText(unheld))
	}
	fact, _, err := c.checker.underSessions(ctx, c.snapshot, c.target(t, sql), unheld.Facts.Tables[0].Relation, unheld.Facts.LockTimeout, 400*time.Millisecond, true)
	if err != nil {
		t.Fatal(err)
	}
	facts := unheld.Facts
	facts.Tables = []tableFact{fact}
	got := judge(facts)
	t.Logf("report:\n%s", reportText(got))
	if want := "PASS PASS PASS FAIL PASS"; got.summary() != want {
		t.Errorf("one-table statement-bound reader-wait writer-bound hold = %s, want %s: a writer waits through both phases, and the hold is 200 ms", got.summary(), want)
	}
	if len(fact.Holds) != 1 || fact.Holds[0].Upper < 200*time.Millisecond || fact.Holds[0].Upper > blockingBound {
		t.Errorf("the hold after a 400 ms wait is bounded by %+v, want one bound from its 200 ms to %s", fact.Holds, blockingBound)
	}
	if reader := fact.Readers[len(fact.Readers)-1]; reader.Phase != phaseGranted || !reader.Blocked || reader.Waited < 550*time.Millisecond {
		t.Errorf("the reader behind the released request is %+v, want one seen blocked through the wait and the hold", reader)
	}
}

func TestOperationsAndIdentityControls(t *testing.T) {
	c := newControls(t)
	for _, row := range []struct {
		name, sql, want string
		check           func(*testing.T, report)
	}{
		{"two_tables_dropped", under250 + under1s + "drop table control_a, control_b;\n", "FAIL PASS PASS PASS PASS", func(t *testing.T, r report) {
			text := reportText(r)
			for _, name := range []string{"public.control_a", "public.control_b"} {
				if len(linesWith(text, "rule=one-table", name)) == 0 {
					t.Errorf("the one-table failure does not name the dropped %s", name)
				}
			}
		}},
		{"a_name_reused_after_a_rename", underBounds + `alter table control_a rename to control_old;
			create table control_a (id bigint);
			lock table control_a in access exclusive mode;`, passing, func(t *testing.T, r report) {
			if tables := r.Facts.Tables; len(tables) != 1 || tables[0].Relation.Name != "control_a" || len(tables[0].Holds) != 1 {
				t.Errorf("the sessions held %+v, want only the table that was control_a before the migration", tables)
			}
		}},
		{"a_partition_under_default_statement_bound", under500 + "lock table control_parted_1 in access exclusive mode;\n", "PASS FAIL PASS PASS PASS", func(t *testing.T, r report) {
			if len(linesWith(reportText(r), "rule=statement-bound", "table=public.control_parted_1", "root=public.control_parted ")) != 1 {
				t.Error("the statement-bound failure does not name both the partition and its root table")
			}
		}},
		{"an_index_dropped_in_a_transaction", underBounds + "drop index control_b_note;\n", passing, func(t *testing.T, r report) {
			if !slices.ContainsFunc(r.Facts.Transactions[0].Locks, func(l existingLock) bool {
				return l.Relation.Name == "control_b" && l.Mode == accessExclusive
			}) {
				t.Error("an ordinary DROP INDEX recorded no ACCESS EXCLUSIVE lock on its table")
			}
		}},
		{"an_index_rebuilt_in_a_transaction", under250 + under1s + "reindex index control_b_note;\n", passing, func(t *testing.T, r report) {
			var table, index existingLock
			for _, lock := range r.Facts.Transactions[0].Locks {
				switch {
				case lock.Relation.Name == "control_b_note" && lock.Mode == accessExclusive:
					index = lock
				case lock.Relation.Name == "control_b" && lock.Mode == share:
					table = lock
				case lock.Relation.Name == "control_b" && lock.Mode == accessExclusive:
					t.Error("REINDEX invented ACCESS EXCLUSIVE on its owner table")
				}
			}
			if table.Relation.OID == 0 || index.Relation.Kind != "i" || index.Relation.TableOID != table.Relation.OID {
				t.Fatalf("REINDEX did not retain distinct table SHARE and raw index ACCESS EXCLUSIVE identities: table=%+v index=%+v", table, index)
			}
			if _, ok := r.Facts.table(table.Relation.OID); !ok {
				t.Fatalf("REINDEX recorded no separate scenario on owner table %s", table.Relation.name())
			}
			fact, ok := r.Facts.table(index.Relation.OID)
			if !ok || fact.Relation.OID == table.Relation.OID || len(fact.Holds) != 1 {
				t.Fatalf("REINDEX recorded no raw index scenario: %+v", fact)
			}
			for _, phase := range []string{phaseQueued, phaseGranted} {
				if !slices.ContainsFunc(fact.Readers, func(p probeFact) bool { return p.Phase == phase && p.Blocked }) {
					t.Errorf("no %s SELECT reader blocked on %s: %+v", phase, index.Relation.name(), fact.Readers)
				}
				if !slices.ContainsFunc(fact.Writers, func(p probeFact) bool { return p.Phase == phase && p.Blocked }) {
					t.Errorf("no %s writer blocked during %s: %+v", phase, index.Relation.name(), fact.Writers)
				}
			}
			wantWait := fmt.Sprintf("[relation-oid=%d mode=%s]", index.Relation.OID, accessShare)
			wantIndex := fmt.Sprintf("index=public.control_b_note oid=%d table-oid=%d", index.Relation.OID, table.Relation.OID)
			lines := linesWith(reportText(r), wantIndex, "reader-wait=", wantWait)
			if len(lines) != 1 || strings.Count(lines[0], wantWait) != 2 {
				t.Errorf("the report does not record queued and granted SELECT waits on raw index %d:\n%s", index.Relation.OID, reportText(r))
			}
		}},
		{"a_table_clustered_by_its_index", underBounds + "cluster control_a using control_a_pkey;\n", passing, func(t *testing.T, r report) {
			var table existingLock
			for _, lock := range r.Facts.strongLocks() {
				if lock.Relation.Name == "control_a" && lock.Mode == accessExclusive {
					table = lock
				}
			}
			if table.Relation.OID == 0 {
				t.Fatalf("CLUSTER strong locks = %+v, want ACCESS EXCLUSIVE on control_a", r.Facts.strongLocks())
			}
			fact, ok := r.Facts.table(table.Relation.OID)
			if !ok || len(fact.Holds) != 1 {
				t.Fatalf("CLUSTER recorded no held scenario on control_a: %+v", fact)
			}
			for _, phase := range []string{phaseQueued, phaseGranted} {
				if !slices.ContainsFunc(fact.Readers, func(p probeFact) bool { return p.Phase == phase && p.Blocked }) {
					t.Errorf("no %s reader blocked on CLUSTER: %+v", phase, fact.Readers)
				}
				if !slices.ContainsFunc(fact.Writers, func(p probeFact) bool { return p.Phase == phase && p.Blocked }) {
					t.Errorf("no %s writer blocked on CLUSTER: %+v", phase, fact.Writers)
				}
			}
		}},
		{"a_materialized_view_refreshed", underBounds + "refresh materialized view control_refresh;\n", passing, func(t *testing.T, r report) {
			var matview existingLock
			for _, lock := range r.Facts.Transactions[0].Locks {
				if lock.Relation.Name == "control_refresh" && lock.Mode == accessExclusive {
					matview = lock
				}
			}
			if matview.Relation.Kind != "m" {
				t.Fatalf("REFRESH recorded no ACCESS EXCLUSIVE lock on saved materialized view: %+v", r.Facts.Transactions[0].Locks)
			}
			view, ok := r.Facts.table(matview.Relation.OID)
			if !ok || view.Relation.Kind != "m" || len(view.Writers) != 0 || len(view.Holds) != 1 {
				t.Fatalf("REFRESH did not retain its read-only materialized-view scenario: %+v", view)
			}
			for _, phase := range []string{phaseQueued, phaseGranted} {
				if !slices.ContainsFunc(view.Readers, func(p probeFact) bool { return p.Phase == phase && p.Blocked }) {
					t.Errorf("no %s SELECT reader blocked on control_refresh: %+v", phase, view.Readers)
				}
			}
			wantWait := fmt.Sprintf("[relation-oid=%d mode=%s]", matview.Relation.OID, accessShare)
			lines := linesWith(reportText(r), "table=public.control_refresh ", "writer=not applicable (materialized view)", wantWait)
			if len(lines) != 1 || strings.Contains(lines[0], "writer-wait=") || strings.Count(lines[0], wantWait) != 2 {
				t.Errorf("REFRESH report does not mark writer not applicable with queued and granted SELECT waits:\n%s", reportText(r))
			}
			ctx := judgingContext(t)
			if err := c.checker.onCopy(ctx, c.snapshot, func(copied *cluster) error {
				conn, err := copied.connect(ctx, applyingRole, applicationDatabase)
				if err != nil {
					return err
				}
				defer func() { _ = conn.Close(ctx) }()
				_, err = conn.Exec(ctx, "insert into control_refresh (id) values (101)")
				t.Logf("PostgreSQL INSERT into control_refresh: %v", err)
				if sqlState(err) != "42809" {
					t.Errorf("INSERT into control_refresh returned %v (SQLSTATE %q), want 42809", err, sqlState(err))
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}},
		{"a_materialized_view_refreshed_above_500ms", "set local lock_timeout = '600ms';\n" + under1s + "refresh materialized view control_refresh;\n", "PASS PASS PASS FAIL PASS", func(t *testing.T, r report) {
			text := reportText(r)
			if len(linesWith(text, "rule=writer-bound", "verdict=FAIL", "lock-bound=600ms")) != 1 {
				t.Errorf("REFRESH above 500 ms did not fail the static writer bound:\n%s", text)
			}
			if len(linesWith(text, "table=public.control_refresh ", "writer=not applicable (materialized view)")) != 1 {
				t.Errorf("REFRESH above 500 ms did not report writer not applicable:\n%s", text)
			}
		}},
		{"an_index_built_concurrently", "-- pgmigrate:non-transactional\ncreate index concurrently if not exists control_a_note on control_a (note);\n", passing, func(t *testing.T, r report) {
			requireConcurrent(t, r, "public.control_a_note", true)
		}},
		{"an_index_dropped_concurrently", "-- pgmigrate:non-transactional\ndrop index concurrently if exists control_b_note;\n", passing, func(t *testing.T, r report) {
			requireConcurrent(t, r, "public.control_b_note", false)
			dropped := r.Facts.Indexes[0].OID
			if !slices.ContainsFunc(r.Facts.Transactions, func(tx transactionFact) bool {
				return tx.DroppedIndex == dropped && slices.ContainsFunc(tx.Locks, func(l existingLock) bool {
					return l.Relation.OID == dropped && l.Mode == accessExclusive
				})
			}) {
				t.Error("no transaction of the drop holds ACCESS EXCLUSIVE on the index that it dropped")
			}
			for _, lock := range r.Facts.strongLocks() {
				t.Errorf("the drop's lock is judged as one that blocks a release: %s", lock)
			}
		}},
		{"an_index_that_exists_built_concurrently", "-- pgmigrate:non-transactional\ncreate index concurrently if not exists control_b_note on control_b (note);\n", passing, func(t *testing.T, r report) {
			if tables := r.Facts.Tables; len(r.Facts.Indexes) != 0 || len(tables) != 1 || tables[0].Relation.Name != "control_b" {
				t.Errorf("a build of an index that exists recorded indexes %+v and sessions on %+v, want none and control_b", r.Facts.Indexes, tables)
			}
		}},
		{"an_absent_index_dropped_concurrently", "-- pgmigrate:non-transactional\ndrop index concurrently if exists control_missing;\n", passing, func(t *testing.T, r report) {
			if len(r.Facts.Indexes) != 0 || len(r.Facts.Tables) != 0 || len(r.Facts.Transactions) == 0 {
				t.Errorf("a drop of no index recorded indexes %+v, tables %+v and %d transactions; want none, none and a record", r.Facts.Indexes, r.Facts.Tables, len(r.Facts.Transactions))
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := c.judge(judgingContext(t), t, row.sql)
			t.Logf("report:\n%s", reportText(got))
			if summary := got.summary(); summary != row.want || got.passed() != (row.want == passing) {
				t.Errorf("one-table statement-bound reader-wait writer-bound hold = %s, passed %t; want %s", summary, got.passed(), row.want)
			}
			if row.check != nil {
				row.check(t, got)
			}
		})
	}
}

func requireConcurrent(t *testing.T, r report, index string, created bool) {
	t.Helper()
	if changes := r.Facts.Indexes; len(changes) != 1 || changes[0].Name != index || changes[0].Created != created {
		t.Fatalf("the operation changed %+v, want %s, created %t", changes, index, created)
	}
	tables := r.Facts.Tables
	if len(tables) != 1 || tables[0].Relation.OID != r.Facts.Indexes[0].TableOID || tables[0].Completed || len(tables[0].Readers) != 1 || len(tables[0].Writers) != 1 {
		t.Fatalf("the sessions held %+v, want the index's own table, waited for once", tables)
	}
	for _, p := range []probeFact{tables[0].Readers[0], tables[0].Writers[0]} {
		if p.Blocked || !p.Unblocked || p.TimedOut {
			t.Errorf("a new session of the table is %+v, want one that passed the waiting operation", p)
		}
	}
	if !slices.ContainsFunc(r.Facts.Transactions, func(tx transactionFact) bool {
		return slices.ContainsFunc(tx.Locks, func(l existingLock) bool {
			return l.Relation.OID == tables[0].Relation.OID && l.Mode == shareUpdateExclusive
		})
	}) {
		t.Error("no record holds the operation's SHARE UPDATE EXCLUSIVE lock on the table")
	}
}
