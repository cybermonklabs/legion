package store

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestThePriorityMembersExclusiveFlagLastsItsTransactionAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	if _, err := db.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('FLAG', 'FLAG', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('FLAG-1', 'FLAG', 1, 'The parent', '{"kind":"user","id":"alice"}', '00000001')`); err != nil {
		t.Fatalf("seed the parent: %v", err)
	}
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection: %v", err)
	}
	defer conn.Release()

	setting := func(q interface {
		QueryRow(context.Context, string, ...any) pgx.Row
	}) string {
		t.Helper()
		var value string
		if err := q.QueryRow(ctx, `select coalesce(current_setting('dispatch.priority_members_exclusive', true), '')`).Scan(&value); err != nil {
			t.Fatalf("read dispatch.priority_members_exclusive: %v", err)
		}
		return value
	}
	lockMode := func(tx pgx.Tx) string {
		t.Helper()
		if _, err := tx.Exec(ctx, `select public.priority_members_lock_shared()`); err != nil {
			t.Fatalf("take the lock: %v", err)
		}
		rows, err := tx.Query(ctx, `
			select mode from pg_locks
			where locktype = 'advisory' and pid = pg_backend_pid() and granted
			  and database = (select oid from pg_database where datname = current_database())
			  and classid = hashtext('dispatch-priority-members')::oid and objid = 0 and objsubid = 2
			order by mode`)
		if err != nil {
			t.Fatalf("read the lock's mode: %v", err)
		}
		modes, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the lock's mode: %v", err)
		}
		return strings.Join(modes, ",")
	}
	makeChild := func(tx pgx.Tx, number int) {
		t.Helper()
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, parent_key, created_by, rank)
			values ($1, 'FLAG', $2, 'A child', 'FLAG-1', '{"kind":"user","id":"alice"}', $3)`,
			fmt.Sprintf("FLAG-%d", number), number, fmt.Sprintf("%08d", number)); err != nil {
			t.Fatalf("make FLAG-%d under FLAG-1: %v", number, err)
		}
	}

	if got := setting(conn); got != "" {
		t.Fatalf("before any transaction the connection reads dispatch.priority_members_exclusive = %q, want nothing set", got)
	}
	marked, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	makeChild(marked, 2)
	if got := setting(marked); got != "on" {
		t.Fatalf("after a child's making the transaction reads dispatch.priority_members_exclusive = %q, want on", got)
	}
	if got := lockMode(marked); got != "ExclusiveLock" {
		t.Fatalf("a marked transaction holds the lock as %q through priority_members_lock_shared, want ExclusiveLock", got)
	}
	if err := marked.Commit(ctx); err != nil {
		t.Fatalf("commit the child's making: %v", err)
	}
	if got := setting(conn); got != "" {
		t.Fatalf("after the commit the connection reads dispatch.priority_members_exclusive = %q, want nothing set", got)
	}

	rolledBack, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	makeChild(rolledBack, 3)
	if err := rolledBack.Rollback(ctx); err != nil {
		t.Fatalf("roll back the second child's making: %v", err)
	}
	if got := setting(conn); got != "" {
		t.Fatalf("after the rollback the connection reads dispatch.priority_members_exclusive = %q, want nothing set", got)
	}

	unmarked, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer unmarked.Rollback(ctx)
	if _, err := unmarked.Exec(ctx, `update issues set status = 'in_progress' where key = 'FLAG-1'`); err != nil {
		t.Fatalf("move FLAG-1's status: %v", err)
	}
	if got := lockMode(unmarked); got != "ShareLock" {
		t.Fatalf("a transaction that wrote no twin's write, on the connection a marked one committed on, holds the lock as %q, want ShareLock", got)
	}
}
