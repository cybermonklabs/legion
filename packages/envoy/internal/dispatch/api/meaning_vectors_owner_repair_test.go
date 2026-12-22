package api

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Removing the repair from maintenancePass leaves this queued stale vector in the old project.
//
//nolint:paralleltest // captureLogs replaces the process-wide default logger.
func TestMaintenancePassRepairsMeaningVectorOwner(t *testing.T) {
	logs := captureLogs(t)
	database := storetest.Open(t)
	ctx := context.Background()
	seedExec(t, database, "source and destination projects", `insert into projects (key, name, default_assignee) values ('MVFROM', 'From', 'alice'), ('MVTO', 'To', 'alice')`)
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("attach the projects' partitions: %v", err)
	}
	seedExec(t, database, "source issue", `insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('MVFROM-1', 'MVFROM', 1, 'Issue', 'todo', '{"kind":"user","id":"alice"}', 'U')`)
	seedExec(t, database, "issue embedding", `insert into embeddings (kind, id, text_snapshot, content_hash, embedding, model, embedded_at)
		values ('issue', 'MVFROM-1', 'test', 'v1', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now())
		on conflict (kind,id) do update set embedding=excluded.embedding, model=excluded.model, embedded_at=excluded.embedded_at`)
	seedExec(t, database, "clear creation repair", `delete from meaning_vectors_owner_repairs`)
	seedExec(t, database, "move issue", `update issues set project_key='MVTO' where key='MVFROM-1'`)
	// The queued move leaves the vector in the old project until the pass runs.
	var oldRows, pending int
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key='MVFROM' and kind='issue' and id='MVFROM-1'`).Scan(&oldRows); err != nil || oldRows != 1 {
		t.Fatalf("control: stale vectors = %d, error %v; want 1", oldRows, err)
	}
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs where kind='issue' and owner_id='MVFROM-1'`).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("control: queued owners = %d, error %v; want 1", pending, err)
	}

	maintenancePass(ctx, database.Pool, store.DefaultMeaningVectorOwnerRepairCopies, nil)

	var newRows int
	if err := database.Pool.QueryRow(ctx, `select count(*) filter (where project_key='MVFROM'), count(*) filter (where project_key='MVTO') from meaning_vectors where kind='issue' and id='MVFROM-1'`).Scan(&oldRows, &newRows); err != nil || oldRows != 0 || newRows != 1 {
		t.Fatalf("after maintenance: old vectors = %d, new vectors = %d, error %v; want 0, 1", oldRows, newRows, err)
	}
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs where kind='issue' and owner_id='MVFROM-1'`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("after maintenance: queued owners = %d, error %v; want 0", pending, err)
	}
	if !strings.Contains(logs.String(), `level=INFO msg="dispatch: meaning vector owners repaired" count=1`) {
		t.Fatalf("missing repaired count: %s", logs.String())
	}
}

// A maintenance pass leaves work beyond its batch for the next pass.
func TestMaintenancePassBoundsMeaningVectorOwnerRepair(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedExec(t, database, "101 queued owners", `insert into meaning_vectors_owner_repairs (kind, owner_id)
		select 'issue', 'missing-' || n from generate_series(1, 101) n`)
	maintenancePass(ctx, database.Pool, store.DefaultMeaningVectorOwnerRepairCopies, nil)
	var pending int
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs`).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("after one pass: queued owners = %d, error %v; want 1", pending, err)
	}
	maintenancePass(ctx, database.Pool, store.DefaultMeaningVectorOwnerRepairCopies, nil)
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("after two passes: queued owners = %d, error %v; want 0", pending, err)
	}
}

// A real database error in repair must not prevent the following search sweep or delivery resume.
//
//nolint:paralleltest // captureLogs replaces the process-wide default logger.
func TestMaintenancePassContinuesAfterMeaningVectorRepairFailure(t *testing.T) {
	logs := captureLogs(t)
	_, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	records := seedSearchRecords(t, database, seededSearchRecord{callerID: "alice"})
	ageSearchRecord(t, database, records[0], "90 days 1 second")
	seedExec(t, database, "make repair queue unavailable", `alter table meaning_vectors_owner_repairs rename to meaning_vectors_owner_repairs_unavailable`)
	resumed := false
	maintenancePass(context.Background(), database.Pool, store.DefaultMeaningVectorOwnerRepairCopies, func(context.Context) error { resumed = true; return nil })
	if left := searchRecordsLeft(t, database); len(left) != 0 {
		t.Fatalf("search sweep did not run after repair failed: %v", left)
	}
	if !resumed {
		t.Fatal("delivery resumption did not run after repair failed")
	}
	if !strings.Contains(logs.String(), `level=ERROR msg="dispatch: meaning vector owner repair failed"`) {
		t.Fatalf("missing repair error: %s", logs.String())
	}
}

// An unreadable transaction horizon warns once and keeps the repair while other maintenance runs.
//
//nolint:paralleltest // captureLogs replaces the process-wide default logger.
func TestMaintenancePassWarnsWhenRepairStatisticsAreUnavailable(t *testing.T) {
	logs := captureLogs(t)
	_, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	ctx := context.Background()
	seedExec(t, database, "queued owner", `insert into meaning_vectors_owner_repairs(kind, owner_id, seen_at) values ('issue', 'missing', clock_timestamp()-interval '1 minute')`)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local track_activities = off`); err != nil {
		t.Skipf("cannot disable tracking for control: %v", err)
	}
	if _, err := tx.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	records := seedSearchRecords(t, database, seededSearchRecord{callerID: "alice"})
	ageSearchRecord(t, database, records[0], "90 days 1 second")
	resumed := false
	maintenancePass(ctx, database.Pool, store.DefaultMeaningVectorOwnerRepairCopies, func(context.Context) error { resumed = true; return nil })
	if left := searchRecordsLeft(t, database); len(left) != 0 || !resumed {
		t.Fatalf("other maintenance after unavailable statistics: search records %v, deliveries resumed %t", left, resumed)
	}
	var pending int
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs where kind='issue' and owner_id='missing'`).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("unavailable statistics: queued owners = %d, error %v; want 1", pending, err)
	}
	want := `level=WARN msg="dispatch: meaning vector owner repair failed"`
	if strings.Count(logs.String(), want) != 1 || !strings.Contains(logs.String(), store.ErrMeaningVectorOwnerRepairStatisticsUnavailable.Error()) {
		t.Fatalf("want one statistics warning, got: %s", logs.String())
	}
}
