package store

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/internal/pgmigrate"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

const (
	hidingTriggersFirstVersion = 20261222230001
	hidingTriggersLastVersion  = 20261222230007
	hidingTriggersCount        = 7
)

// TestTheHidingTriggerMigrationsApplyBesideWritesInBothLockOrders proves that the hiding trigger
// migrations apply beside writes that lock an owner table and its issue in opposite orders, that
// neither write ever waits on a session that waits on it, and that no migration of the set locks
// both tables (requireMigrationsApplyBesideWritesInBothLockOrders says how), for the two pairs whose
// writes close such a cycle:
//
//   - comments and issues: a comment write, which inserts a comment on an issue and then appends the
//     issue's event (`update issues … where issues.key = $1`, events/broker.go), beside an issue
//     write, which inserts an issue and then a comment on it;
//   - asks and issues: an ask write and an issue write of the same two shapes.
//
// Each migration locks at most one existing owner table, so a write waits behind a migration for at
// most the runner's lock_timeout, the structure store/issue_resolved_test.go states for its own
// migrations.
//
// Negative control: the six triggers back in one migration (20261222230002 to 20261222230007's
// statements moved into 20261222230001 and those files removed, hidingTriggersCount 1, the last
// version 20261222230001). The two-table check fails it on every machine, naming 20261222230001,
// comments and issues (and asks and issues), since it reads the migration's statements and no
// timing.
func TestTheHidingTriggerMigrationsApplyBesideWritesInBothLockOrders(t *testing.T) {
	t.Parallel()
	setup := func(project string) []lockOrderStatement {
		return []lockOrderStatement{
			{"the project", `insert into projects (key, name, default_assignee) values ('` + project + `', 'Lock order', 'alice@d.example')`, nil},
			{"the issue", `insert into issues (key, project_key, number, title, created_by, rank)
		values ('` + project + `-1', '` + project + `', 1, 'Parent', '{"kind":"user","id":"alice"}', '00000001')`, nil},
		}
	}
	event := `update issues set last_seq = last_seq + 1 where issues.key = $1`
	newIssue := func(project string) lockOrderStatement {
		return lockOrderStatement{"issue", `insert into issues (key, project_key, number, title, created_by, rank)
		values ('` + project + `-2', '` + project + `', 2, 'Another', '{"kind":"user","id":"alice"}', '00000002')`, nil}
	}
	t.Run("comments and issues", func(t *testing.T) {
		t.Parallel()
		const insertComment = `insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'Lock order')`
		requireMigrationsApplyBesideWritesInBothLockOrders(t, migrationLockOrder{
			projection: "meaning_vectors hiding triggers (comments)",
			first:      hidingTriggersFirstVersion,
			last:       hidingTriggersLastVersion,
			count:      hidingTriggersCount,
			tables:     [2]string{"issues", "comments"},
			setup:      setup("HTLC"),
			held: lockOrderWrite{name: "comment write",
				first:     lockOrderStatement{"comment", insertComment, []any{"HTLC-1"}},
				second:    lockOrderStatement{"event", event, []any{"HTLC-1"}},
				committed: `select exists (select from comments where issue_key = 'HTLC-1')`},
			other: lockOrderWrite{name: "issue write",
				first:     newIssue("HTLC"),
				second:    lockOrderStatement{"comment", insertComment, []any{"HTLC-2"}},
				committed: `select exists (select from issues where key = 'HTLC-2') and exists (select from comments where issue_key = 'HTLC-2')`},
		})
	})
	t.Run("asks and issues", func(t *testing.T) {
		t.Parallel()
		const insertAsk = `insert into asks (issue_key, author, question) values ($1, '{"kind":"user","id":"alice"}', 'Lock order?')`
		requireMigrationsApplyBesideWritesInBothLockOrders(t, migrationLockOrder{
			projection: "meaning_vectors hiding triggers (asks)",
			first:      hidingTriggersFirstVersion,
			last:       hidingTriggersLastVersion,
			count:      hidingTriggersCount,
			tables:     [2]string{"issues", "asks"},
			setup:      setup("HTLA"),
			held: lockOrderWrite{name: "ask write",
				first:     lockOrderStatement{"ask", insertAsk, []any{"HTLA-1"}},
				second:    lockOrderStatement{"event", event, []any{"HTLA-1"}},
				committed: `select exists (select from asks where issue_key = 'HTLA-1')`},
			other: lockOrderWrite{name: "issue write",
				first:     newIssue("HTLA"),
				second:    lockOrderStatement{"ask", insertAsk, []any{"HTLA-2"}},
				committed: `select exists (select from issues where key = 'HTLA-2') and exists (select from asks where issue_key = 'HTLA-2')`},
		})
	})
}

type lockOrderStatement struct {
	what      string
	sql       string
	arguments []any
}

type lockOrderWrite struct {
	name          string
	first, second lockOrderStatement
	committed     string
}

type migrationLockOrder struct {
	projection  string
	first, last int
	count       int
	tables      [2]string
	setup       []lockOrderStatement
	held, other lockOrderWrite
}

func requireMigrationsApplyBesideWritesInBothLockOrders(t *testing.T, race migrationLockOrder) {
	t.Helper()
	ctx := context.Background()

	migrations := shippedMigrations(t)
	var set []pgmigrate.Migration
	for _, migration := range migrations {
		if migration.Version >= race.first && migration.Version <= race.last {
			set = append(set, migration)
		}
	}
	if len(set) != race.count {
		t.Fatalf("the shipped set holds %d migrations from %d through %d, want the %d of %s",
			len(set), race.first, race.last, race.count, race.projection)
	}
	for _, migration := range set {
		tables := pgmigrate.TouchedTables(migration.SQL)
		t.Logf("%s touches %v", migration.Name, tables)
		var both []string
		for _, table := range tables {
			if slices.Contains(race.tables[:], table) {
				both = append(both, table)
			}
		}
		if len(both) > 1 {
			t.Errorf("%s locks %v: a migration that holds the lock of one of %s and %s while it waits for the other waits on a writer that waits on it", migration.Name, both, race.tables[0], race.tables[1])
		}
	}

	db := openMigratedTestStore(t, migrationBefore(t, race.first))
	for _, statement := range race.setup {
		if _, err := db.Pool.Exec(ctx, statement.sql, statement.arguments...); err != nil {
			t.Fatalf("write %s: %v", statement.what, err)
		}
	}

	heldConn, heldWrite := openWriteTx(t, ctx, db, race.held.name)
	if _, err := heldWrite.Exec(ctx, race.held.first.sql, race.held.first.arguments...); err != nil {
		t.Fatalf("the %s's %s: %v", race.held.name, race.held.first.what, err)
	}
	otherConn, otherWrite := openWriteTx(t, ctx, db, race.other.name)
	if _, err := otherWrite.Exec(ctx, race.other.first.sql, race.other.first.arguments...); err != nil {
		t.Fatalf("the %s's %s: %v", race.other.name, race.other.first.what, err)
	}
	heldPID, otherPID := int32(heldConn.PgConn().PID()), int32(otherConn.PgConn().PID())

	writeNames := map[int32]string{heldPID: "the " + race.held.name, otherPID: "the " + race.other.name}
	writePIDs := []int32{heldPID, otherPID}
	cycles := map[[2]int32]bool{}
	readTheCycles := func() {
		t.Helper()
		rows, err := db.Pool.Query(ctx, `
			select w.pid, b.pid
			from unnest($1::int[]) as w(pid)
			cross join lateral unnest(pg_blocking_pids(w.pid)) as b(pid)
			where w.pid = any(pg_blocking_pids(b.pid))
		`, writePIDs)
		if err != nil {
			t.Fatalf("read the wait cycles of the two writes: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var waiter, blocker int32
			if err := rows.Scan(&waiter, &blocker); err != nil {
				t.Fatalf("scan a wait cycle of the two writes: %v", err)
			}
			if pair := [2]int32{waiter, blocker}; !cycles[pair] {
				cycles[pair] = true
				t.Errorf("%s (backend %d) waits on backend %d, which waits on it: a wait cycle between a write and a migration", writeNames[waiter], waiter, blocker)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate the wait cycles of the two writes: %v", err)
		}
	}

	db.locking.RetryBudget = threeAttempts
	fake := underLocking(db, 0)
	type attempt struct {
		name   string
		number int
		err    error
	}
	attempted := make(chan attempt, len(set)*threeAttemptCount)
	type applied struct {
		name string
		err  error
	}
	migrated := make(chan []applied, 1)
	go func() {
		var results []applied
		for _, migration := range set {
			number := 0
			err := db.locking.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
				number++
				_, err := db.applyMigrationOnce(ctx, db.locking, migrations, migration, nil, true)
				attempted <- attempt{migration.Name, number, err}
				return err
			})
			results = append(results, applied{migration.Name, err})
			if err != nil {
				break
			}
		}
		migrated <- results
	}()

	migrationsEnded := false
	behind := testwait.Until(t, "a migration to wait behind the "+race.other.name+", or the runner to arm its pause after an attempt that waited behind it until the server's lock_timeout", func() (string, bool) {
		readTheCycles()
		if len(migrated) == 1 {
			migrationsEnded = true
			return "the migrations ended", true
		}
		if pause := theRunnersPause(fake, false); pause != 0 {
			return fmt.Sprintf("an attempt waited behind the %s until its lock_timeout, and the runner armed its %s pause", race.other.name, pause), true
		}
		var waits bool
		if err := db.Pool.QueryRow(ctx, `
			select exists (select 1 from pg_stat_activity where pid in (`+runnerBackend+`) and `+lockwaittest.Waiting+` and $2 = any(pg_blocking_pids(pid)))
		`, migrationLockKey, otherPID).Scan(&waits); err != nil {
			t.Fatalf("read whether the runner's migration waits behind the %s: %v", race.other.name, err)
		}
		if waits {
			return "a migration waits behind the " + race.other.name, true
		}
		return "no migration waits behind the " + race.other.name + ", and the runner has armed no pause", false
	})
	t.Logf("while the test holds the %s: %s", race.other.name, behind)
	if migrationsEnded {
		t.Fatalf("the migrations ended before any waited behind the %s, so the writes no longer overlap them: %+v", race.other.name, <-migrated)
	}

	heldStep := "the " + race.held.name + "'s " + race.held.second.what + " and commit"
	heldSecond := make(chan error, 1)
	go func() {
		_, err := heldWrite.Exec(ctx, race.held.second.sql, race.held.second.arguments...)
		if err == nil {
			err = heldWrite.Commit(ctx)
		}
		heldSecond <- err
	}()
	testwait.Until(t, "the "+race.held.name+"'s "+race.held.second.what+" to wait or end", func() (bool, bool) {
		readTheCycles()
		if len(heldSecond) == 1 {
			return true, true
		}
		var waits bool
		if err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_locks where pid = $1 and not granted)`, heldPID).Scan(&waits); err != nil {
			t.Fatalf("read whether the %s waits: %v", race.held.name, err)
		}
		return waits, waits
	})

	otherStep := "the " + race.other.name + "'s " + race.other.second.what + " and commit"
	otherSecond := make(chan error, 1)
	go func() {
		_, err := otherWrite.Exec(ctx, race.other.second.sql, race.other.second.arguments...)
		if err == nil {
			err = otherWrite.Commit(ctx)
		}
		otherSecond <- err
	}()

	var results []applied
	var heldErr, otherErr error
	heldEnded, otherEnded := false, false
	testwait.Until(t, "the "+race.projection+" migrations and both writes to end, the test moving the store's clock past each pause the runner arms between two attempts once neither write of its own is open", func() (string, bool) {
		readTheCycles()
		if !migrationsEnded {
			select {
			case results = <-migrated:
				migrationsEnded = true
			default:
			}
		}
		if !heldEnded {
			select {
			case heldErr = <-heldSecond:
				heldEnded = true
			default:
			}
		}
		if !otherEnded {
			select {
			case otherErr = <-otherSecond:
				otherEnded = true
			default:
			}
		}
		var left []string
		if !migrationsEnded {
			left = append(left, "the migrations")
		}
		if !heldEnded {
			left = append(left, heldStep)
		}
		if !otherEnded {
			left = append(left, otherStep)
		}
		if len(left) == 0 {
			return "the migrations and both writes ended", true
		}
		if heldEnded && otherEnded {
			if pause := theRunnersPause(fake, true); pause != 0 {
				return fmt.Sprintf("moved the store's clock past the runner's %s pause between two attempts; still running: %v", pause, left), false
			}
		}
		return fmt.Sprintf("still running: %v; armed on the store's clock: %v", left, fake.Armed()), false
	})

	close(attempted)
	for a := range attempted {
		switch state := ReadSQLState(a.err); {
		case a.err == nil:
			t.Logf("%s applied on attempt %d beside both writes", a.name, a.number)
		case state.Is(pgerrcode.DeadlockDetected):
			t.Errorf("%s deadlocked (%s) with the two writes on attempt %d: %v", a.name, pgerrcode.DeadlockDetected, a.number, a.err)
		case state.Is(pgerrcode.LockNotAvailable):
			t.Logf("%s gave up on its lock wait (%s) on attempt %d, and the runner tried it again: %v", a.name, pgerrcode.LockNotAvailable, a.number, a.err)
		default:
			t.Logf("%s failed on attempt %d: %v", a.name, a.number, a.err)
		}
	}
	applies := 0
	for _, r := range results {
		if r.err != nil {
			t.Errorf("apply %s beside the two writes: %v", r.name, r.err)
			continue
		}
		applies++
	}
	if applies != race.count {
		t.Errorf("%d of the %d %s migrations applied", applies, race.count, race.projection)
	}
	for _, w := range []struct {
		name string
		err  error
	}{
		{heldStep, heldErr},
		{otherStep, otherErr},
	} {
		switch {
		case ReadSQLState(w.err).Is(pgerrcode.DeadlockDetected):
			t.Errorf("%s deadlocked (%s) with the migrations: %v", w.name, pgerrcode.DeadlockDetected, w.err)
		case w.err != nil:
			t.Errorf("%s: %v", w.name, w.err)
		}
	}
	for _, migration := range set {
		var recorded bool
		if err := db.Pool.QueryRow(ctx, `select exists (select from schema_migrations where version = $1)`, migration.Version).Scan(&recorded); err != nil {
			t.Fatalf("read schema_migrations: %v", err)
		}
		if !recorded {
			t.Errorf("schema_migrations does not record %d, %s's version", migration.Version, migration.Name)
		}
	}
	for _, w := range []lockOrderWrite{race.held, race.other} {
		var there bool
		if err := db.Pool.QueryRow(ctx, w.committed).Scan(&there); err != nil {
			t.Fatalf("read what the %s committed: %v", w.name, err)
		}
		if !there {
			t.Errorf("the rows the %s commits are not there (%s): its transaction did not commit", w.name, w.committed)
		}
	}
}
