package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

const personNodesInIndexVersion = 20261231110458

func TestThePersonNodesInIndexBuildHoldsOffNoWriteOfGraphTuples(t *testing.T) {
	t.Parallel()
	tie := func(comment, kind, toKind, to string) string {
		return fmt.Sprintf(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('comment', '%s', '%s', '%s', '%s', now(), '{"kind":"user","id":"alice"}', 0)`, comment, kind, toKind, to)
	}
	requireTheConcurrentBuildHoldsOffNoWrite(t, concurrentBuild{
		version: personNodesInIndexVersion, index: "graph_tuples_person_nodes_in", table: "graph_tuples",
		seed: []string{
			tie("comment-1", "delivered_to", "session", "session-1"),
			tie("comment-1", "authored_by", "person", "alice"),
			tie("comment-1", "alias_of", "person", "alice"),
		},
		older:  []string{tie("comment-2", "delivered_to", "session", "session-1")},
		beside: tie("comment-3", "authored_by", "person", "alice"),
	})
}

type concurrentBuild struct {
	version      int
	index, table string
	seed, older  []string
	beside       string
}

func requireTheConcurrentBuildHoldsOffNoWrite(t *testing.T, build concurrentBuild) {
	t.Helper()
	ctx := context.Background()
	db := openMigratedTestStore(t, migrationBefore(t, build.version))
	for _, statement := range build.seed {
		execFixture(t, ctx, db, "seed the store", statement)
	}
	var relation uint32
	if err := db.Pool.QueryRow(ctx, `select to_regclass($1)::oid`, build.table).Scan(&relation); err != nil {
		t.Fatalf("read the oid of %s: %v", build.table, err)
	}

	olderConn, older := openWriteTx(t, ctx, db, "older write")
	for _, statement := range build.older {
		if _, err := older.Exec(ctx, statement); err != nil {
			t.Fatalf("the older write of %s (%s): %v", build.table, statement, err)
		}
	}
	olderPID := int(olderConn.PgConn().PID())

	built := applyMigrationsAsync(t, ctx, db, build.version, build.version)
	buildPID := testwait.Until(t, "the build of "+build.index+" to wait behind the older write of "+build.table, func() (int, bool) {
		select {
		case attempts := <-built:
			t.Fatalf("the build of %s ended before it waited behind the older write of %s, so nothing of its locks beside a write was read: %+v", build.index, build.table, attempts)
		default:
		}
		var pid int
		if err := db.Pool.QueryRow(ctx, `
			select coalesce((select pid from pg_stat_activity
			                 where pid in (`+runnerBackend+`) and `+lockwaittest.Waiting+` and $2 = any(pg_blocking_pids(pid))
			                 limit 1), 0)`, migrationLockKey, olderPID).Scan(&pid); err != nil {
			t.Fatalf("read whether the runner's build waits behind the older write: %v", err)
		}
		return pid, pid != 0
	})

	rows, err := db.Pool.Query(ctx, `
		select locktype, mode, granted, relation = $2::oid
		from pg_locks
		where pid = $1 and (not granted or relation = $2::oid)
		order by granted desc, locktype, mode`, buildPID, relation)
	if err != nil {
		t.Fatalf("read the build's locks: %v", err)
	}
	type buildLock struct {
		locktype, mode   string
		granted, onTable bool
	}
	locks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (buildLock, error) {
		var l buildLock
		var onTable *bool
		err := row.Scan(&l.locktype, &l.mode, &l.granted, &onTable)
		l.onTable = onTable != nil && *onTable
		return l, err
	})
	if err != nil {
		t.Fatalf("read the build's locks: %v", err)
	}
	var read []string
	holdsShareUpdateExclusive := false
	for _, l := range locks {
		read = append(read, fmt.Sprintf("%s %s on %s=%t granted=%t", l.locktype, l.mode, build.table, l.onTable, l.granted))
		if !l.onTable {
			continue
		}
		if l.mode == "ShareUpdateExclusiveLock" && l.granted {
			holdsShareUpdateExclusive = true
		}
		if aboveShareUpdateExclusive[l.mode] {
			t.Errorf("the build of %s (backend %d) takes %s on %s (granted %t) while it waits behind the older write, above the SHARE UPDATE EXCLUSIVE a concurrent build takes, which holds off every write of %s",
				build.index, buildPID, l.mode, build.table, l.granted, build.table)
		}
	}
	t.Logf("the build of %s (backend %d) waits behind the older write (backend %d), with these locks on %s and these waits: %v", build.index, buildPID, olderPID, build.table, read)
	if !holdsShareUpdateExclusive {
		t.Errorf("the build of %s (backend %d) holds no SHARE UPDATE EXCLUSIVE on %s while it waits behind the older write, which a concurrent build holds: %v", build.index, buildPID, build.table, read)
	}

	writer, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the third session: %v", err)
	}
	t.Cleanup(func() { writer.Close(context.Background()) })
	writerPID := int(writer.PgConn().PID())
	wrote := make(chan error, 1)
	go func() {
		_, err := writer.Exec(ctx, build.beside)
		wrote <- err
	}()
	committed := testwait.Until(t, "the third session's write ("+build.beside+") to commit or to wait on a lock", func() (bool, bool) {
		select {
		case err := <-wrote:
			if err != nil {
				t.Fatalf("the third session's write (%s): %v", build.beside, err)
			}
			return true, true
		default:
		}
		var waits bool
		if err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity where pid = $1 and `+lockwaittest.Waiting+`)`, writerPID).Scan(&waits); err != nil {
			t.Fatalf("read whether the third session's write waits: %v", err)
		}
		return false, waits
	})
	if committed {
		var stillWaits bool
		if err := db.Pool.QueryRow(ctx, `select $2::int = any(pg_blocking_pids($1))`, buildPID, olderPID).Scan(&stillWaits); err != nil {
			t.Fatalf("read whether the build still waits behind the older write: %v", err)
		}
		if !stillWaits {
			t.Errorf("the build of %s (backend %d) no longer waits behind the older write once the third session's write committed, so the write did not overlap the build's wait", build.index, buildPID)
		} else {
			t.Logf("the third session's write (%s, backend %d) committed while the build waited behind the older write", build.beside, writerPID)
		}
	} else {
		var blockers []int32
		if err := db.Pool.QueryRow(ctx, `select pg_blocking_pids($1)`, writerPID).Scan(&blockers); err != nil {
			t.Fatalf("read what the third session's write waits behind: %v", err)
		}
		t.Errorf("the third session's write (%s, backend %d) waits on a lock while the build of %s waits behind the older write, behind backends %v (the build is %d): the build holds off a write of %s",
			build.beside, writerPID, build.index, blockers, buildPID, build.table)
	}

	if err := older.Commit(ctx); err != nil {
		t.Fatalf("commit the older write: %v", err)
	}
	attempts := testwait.Receive(t, "the build of "+build.index+" to end", built)
	if !committed {
		if err := testwait.Receive(t, "the third session's write to end", wrote); err != nil {
			t.Errorf("the third session's write (%s), after the older write committed: %v", build.beside, err)
		}
	}
	requireMigrationsApplied(t, attempts, 1, build.index+" migration")
	var recorded, valid, ready bool
	if err := db.Pool.QueryRow(ctx, `
		select exists (select from schema_migrations where version = $1),
		       coalesce((select indisvalid from pg_index where indexrelid = to_regclass($2)), false),
		       coalesce((select indisready from pg_index where indexrelid = to_regclass($2)), false)`,
		build.version, build.index).Scan(&recorded, &valid, &ready); err != nil {
		t.Fatalf("read the index %s and the record of its migration: %v", build.index, err)
	}
	if !recorded || !valid || !ready {
		t.Errorf("after the older write committed, the migration is recorded %t and the index %s is valid %t and ready %t, want all three", recorded, build.index, valid, ready)
	}
}

var aboveShareUpdateExclusive = map[string]bool{
	"ShareLock": true, "ShareRowExclusiveLock": true, "ExclusiveLock": true, "AccessExclusiveLock": true,
}
