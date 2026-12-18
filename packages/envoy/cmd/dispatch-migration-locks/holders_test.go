package main

import (
	"net/url"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The holders stand for the newest release's reads and writes: when startHolders returns, a reader
// session holds ACCESS SHARE and a writer session ROW EXCLUSIVE on the relation, granted, each in a
// READ COMMITTED transaction left idle with no snapshot (backend_xmin null). READ COMMITTED shows
// in what they read: a row another session commits while they hold their locks is seen by the
// holder's next statement, which a REPEATABLE READ transaction, the control row, does not see, and
// whose snapshot stays held. A view's holders lock it and its table; a sequence's writer takes its
// ROW EXCLUSIVE with nextval, since LOCK TABLE refuses a sequence.
func TestHoldersTakeAccessShareAndRowExclusiveInReadCommitted(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	testServerURL := serverURL(t)
	databaseURL := testdb.DatabaseOn(t, testServerURL, "", "dml_holders")
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(ctx) })
	if _, err := conn.Exec(ctx, `create table things (id bigint primary key, kind text);
		create view things_view as select id, kind from things;
		create sequence loose_sequence`); err != nil {
		t.Fatal(err)
	}
	cat, err := readCatalog(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(testServerURL)
	if err != nil {
		t.Fatal("the server URL does not parse")
	}
	s := &server{url: parsed, prefix: "dispatch_migration_locks_holders_test"}
	database := databaseName(t, databaseURL)

	type lock struct {
		pid     int32
		mode    string
		granted bool
	}
	locksOn := func(relation string, pids []int32) []lock {
		t.Helper()
		rows, err := conn.Query(ctx, `select l.pid, l.mode, l.granted from pg_locks l
			where l.locktype = 'relation' and l.relation = to_regclass($1::text) and l.pid = any($2::int[])
			order by l.pid, l.mode`, relation, pids)
		if err != nil {
			t.Fatal(err)
		}
		locks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (lock, error) {
			var l lock
			err := row.Scan(&l.pid, &l.mode, &l.granted)
			return l, err
		})
		if err != nil {
			t.Fatal(err)
		}
		return locks
	}
	holds := func(locks []lock, pid int32, mode string) bool {
		return slices.Contains(locks, lock{pid: pid, mode: mode, granted: true})
	}

	for i, row := range []struct {
		relation string
		also     string
	}{
		{"things", ""},
		{"things_view", "things"},
		{"loose_sequence", ""},
	} {
		t.Run(row.relation, func(t *testing.T) {
			h, err := startHolders(ctx, s, database, cat.byName[row.relation], []string{holdRead, holdWrite})
			if err != nil {
				t.Fatal(err)
			}
			defer h.release()
			if !slices.Equal(h.kinds, []string{holdRead, holdWrite}) {
				t.Fatalf("holders %v, want a reader and a writer", h.kinds)
			}
			reader, writer := int32(h.conns[0].PgConn().PID()), int32(h.conns[1].PgConn().PID())
			for _, relation := range []string{row.relation, row.also} {
				if relation == "" {
					continue
				}
				locks := locksOn(relation, []int32{reader, writer})
				if !holds(locks, reader, "AccessShareLock") || !holds(locks, writer, "RowExclusiveLock") {
					t.Errorf("on %s the holders hold %+v; want the reader (%d) granted ACCESS SHARE and the writer (%d) granted ROW EXCLUSIVE", relation, locks, reader, writer)
				}
			}
			var idle, snapshots int
			if err := conn.QueryRow(ctx, `select count(*) filter (where state = 'idle in transaction'), count(*) filter (where backend_xmin is not null)
				from pg_stat_activity where pid = any($1::int[])`, []int32{reader, writer}).Scan(&idle, &snapshots); err != nil {
				t.Fatal(err)
			}
			if idle != 2 || snapshots != 0 {
				t.Errorf("%d holders idle in their transactions and %d holding a snapshot; want both idle and none", idle, snapshots)
			}
			if row.relation == "loose_sequence" {
				return
			}
			// A row committed now is seen by the reader's next statement: READ COMMITTED.
			id := int64(100 + i)
			if _, err := conn.Exec(ctx, "insert into things (id, kind) values ($1, 'committed after the holders')", id); err != nil {
				t.Fatal(err)
			}
			var seen int
			if err := h.conns[0].QueryRow(ctx, "select count(*) from "+row.relation+" where id = $1", id).Scan(&seen); err != nil {
				t.Fatal(err)
			}
			if seen != 1 {
				t.Errorf("the reader holder sees %d of the row committed after it took its lock, want 1 under READ COMMITTED", seen)
			}
		})
	}

	// The control: a REPEATABLE READ transaction that read before the commit keeps its snapshot and
	// does not see the row, so the rows above tell the isolation levels apart.
	control, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close(ctx)
	if _, err := control.Exec(ctx, "begin isolation level repeatable read"); err != nil {
		t.Fatal(err)
	}
	if _, err := control.Exec(ctx, "select from things limit 0"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "insert into things (id, kind) values (200, 'committed after the control')"); err != nil {
		t.Fatal(err)
	}
	var seen int
	if err := control.QueryRow(ctx, "select count(*) from things where id = 200").Scan(&seen); err != nil {
		t.Fatal(err)
	}
	var snapshot bool
	if err := conn.QueryRow(ctx, "select backend_xmin is not null from pg_stat_activity where pid = $1", control.PgConn().PID()).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	if seen != 0 || !snapshot {
		t.Errorf("the REPEATABLE READ control sees %d of the later row and holds a snapshot %t; want 0 and true", seen, snapshot)
	}
}
