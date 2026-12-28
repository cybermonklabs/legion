package api

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

func TestIssueResolvedCopiesFollowIssues(t *testing.T) {
	t.Parallel()
	handler, database, _, s := newRegisteredTestServer(t, testServerOptions{})
	seedPeople(t, database, "alice")
	createTestProject(t, handler, "AA")
	seedExec(t, database, "create parent and child", `insert into issues
		(key,project_key,number,title,status,created_by,rank,priority,parent_key) values
		('AA-1','AA',1,'Root','todo','{"kind":"user","id":"alice"}','U1',1,null),
		('AA-2','AA',2,'Child','todo','{"kind":"user","id":"alice"}','U2',null,'AA-1')`)
	check := func(level int) {
		t.Helper()
		var count int
		err := database.Pool.QueryRow(t.Context(), `select count(*) from issues i
			join issue_resolved r on r.issue_key=i.key
			where (r.rank,r.created_at,r.updated_at,r.project_key,r.status,r.priority) =
			      (i.rank,i.created_at,i.updated_at,i.project_key,i.status,$1::smallint)`, level).Scan(&count)
		if err != nil || count != 2 {
			t.Fatalf("matched %d of 2 stored issue rows at P%d: %v", count, level, err)
		}
	}
	check(1)
	seedExec(t, database, "change order and inherited level", `update issues set rank='U3',
		updated_at=updated_at+interval '1 second', status='in_progress', priority=0 where key='AA-1'`)
	check(0)
	ctx := t.Context()
	if s.issueOrderFilled(ctx) {
		t.Fatal("the order fill has not run")
	}
	seedExec(t, database, "simulate rows written before the order migration", `update issue_resolved
		set rank=null, created_at=null, updated_at=null, project_key=null, status=null`)
	if n, err := database.FillIssueOrder(ctx); err != nil || n != 2 {
		t.Fatalf("filled %d issues, want 2: %v", n, err)
	}
	check(0)
	if !s.issueOrderFilled(ctx) || s.issueOrderFilled(asof.WithCut(ctx, asof.CutAt(s.clock().Now()))) {
		t.Fatal("completed copies must serve current reads only")
	}
	if n, err := database.FillIssueOrder(ctx); err != nil || n != 0 {
		t.Fatalf("completed fill repeated %d issues: %v", n, err)
	}
}

func TestIssueOrderRefreshSharesThePriorityWriterLock(t *testing.T) {
	t.Parallel()
	handler, db, _, _ := newRegisteredTestServer(t, testServerOptions{})
	seedPeople(t, db, "alice")
	createTestProject(t, handler, "AA")
	seedExec(t, db, "seed a ranked issue", `insert into issues
		(key,project_key,number,title,status,created_by,rank)
		values ('AA-1','AA',1,'Task','todo','{"kind":"user","id":"alice"}','U1')`)

	ctx := t.Context()
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select public.priority_members_lock_shared()`); err != nil {
		t.Fatal(err)
	}

	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	if _, err := writer.Exec(ctx, `set local lock_timeout='2s'`); err != nil {
		t.Fatal(err)
	}
	var updatedAt time.Time
	if err := writer.QueryRow(ctx, `update issues set updated_at=updated_at+interval '1 second'
		where key='AA-1' returning updated_at`).Scan(&updatedAt); err != nil {
		t.Fatal(err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("order refresh blocked by an ordinary priority writer: %v", err)
	}

	var projectedAt time.Time
	if err := db.Pool.QueryRow(ctx, `select updated_at from issue_resolved where issue_key='AA-1'`).Scan(&projectedAt); err != nil {
		t.Fatal(err)
	}
	if !projectedAt.Equal(updatedAt) {
		t.Fatalf("projected update time %v, want %v", projectedAt, updatedAt)
	}
}

func TestOrderFillWaitsAndResumesAfterTheLastCommit(t *testing.T) {
	t.Parallel()
	handler, db, _, s := newRegisteredTestServer(t, testServerOptions{})
	seedPeople(t, db, "alice")
	createTestProject(t, handler, "AA")
	seedExec(t, db, "seed two batches", `insert into issues
		(key,project_key,number,title,status,created_by,rank)
		select 'AA-' || n,'AA',n,'before','todo','{"kind":"user","id":"alice"}','U' || n
		from generate_series(1,501) n`)
	ctx := t.Context()
	var original string
	if err := db.Pool.QueryRow(ctx, `select migration_xid::text from issue_order_fill`).Scan(&original); err != nil {
		t.Fatal(err)
	}
	before, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer before.Rollback(ctx)
	if _, err := before.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatal(err)
	}
	seedExec(t, db, "mark a migration newer than the writer", `update issue_order_fill set migration_xid=pg_current_xact_id()`)
	seedExec(t, db, "leave old copies missing", `update issue_resolved set rank=null`)
	if n, err := db.FillIssueOrder(ctx); err == nil || n != 0 || s.issueOrderFilled(ctx) {
		t.Fatalf("older writer ignored, filled %d: %v", n, err)
	}
	if err := before.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	seedExec(t, db, "restore the original migration horizon", `update issue_order_fill set migration_xid=$1::text::xid8`, original)
	seedExec(t, db, "block the final key", `alter table issue_resolved
		add constraint hold_last check(issue_key <> 'AA-99' or rank is null)`)
	if n, err := db.FillIssueOrder(ctx); err == nil || n != 500 || s.issueOrderFilled(ctx) {
		t.Fatalf("expected a failure after 500 committed keys, got %d: %v", n, err)
	}
	seedExec(t, db, "release the final key", `alter table issue_resolved drop constraint hold_last`)
	if n, err := db.FillIssueOrder(ctx); err != nil || n != 1 || !s.issueOrderFilled(ctx) {
		t.Fatalf("resumed %d keys, want 1: %v", n, err)
	}
	var matching int
	if err := db.Pool.QueryRow(ctx, `select count(*) from issues i join issue_resolved r
		on r.issue_key=i.key and r.rank=i.rank`).Scan(&matching); err != nil || matching != 501 {
		t.Fatalf("restored %d of 501 order keys: %v", matching, err)
	}
}
