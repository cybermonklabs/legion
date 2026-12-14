package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestMigrationIndexBuildTime loads pod_resumes, project_pause_pod_holds and project_pauses
// to production sizes (INFRA's 2026-12-12 10:44Z read), builds the five indexes of migration
// 20261211095649 in one transaction, and reports wall time.
func TestMigrationIndexBuildTime(t *testing.T) {
	ctx := context.Background()
	dsn := migratedStoreTemplate.Clone(t, "legion_migration_time")
	st := meteredStore(t, dsn, nil)

	// Load pod_resumes: insert 93k, delete 12k = 81k live + 12k dead, matching INFRA's
	// 80,783 live + 11,757 dead (25.2 MB heap at 2026-12-12 10:44Z).
	t.Log("seeding pod_resumes: 93000 inserted, 12000 deleted = 81000 live + 12000 dead")
	if _, err := st.Pool().Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select 'legion-legion-legion-'||n||'-implementer', 'legion', 'LEGION-'||n, 'LEGION-'||n,
			'implementer', 0, 's'||n, '', 'retired', 0,0,0,0 from generate_series(1,93000) n`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into project_pauses (project, began_at, by_kind, reason, ended_at, ended_by_kind, ended_by_session)
		select 'LEGION', now() - (n || ' hours')::interval, 'operator', 'seed-'||n,
			now() - (n || ' hours')::interval + interval '1 minute', 'operator', ''
		from generate_series(1,8) n`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into project_pause_pod_holds (pause_id, project, issue, held_at, ended_at, ended_why)
		select p.id, 'LEGION', 'LEGION-'||row_number() over (), p.began_at, p.ended_at, 'resumed'
		from project_pauses p cross join generate_series(1, 245) n
		limit 1960`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into pod_resumes (release_id, project, issue, role, claim, kind, at, clock_at, pause_id, first_turn_at)
		select 0, 'legion', 'LEGION-'||(n%1000+1), 'implementer',
			'legion-legion-legion-'||(n%1000+1)||'-implementer', 'pause',
			now() - (n || ' minutes')::interval, now() - (n || ' minutes')::interval,
			(select id from project_pauses order by id limit 1), now()
		from generate_series(1,93000) n`); err != nil {
		t.Fatal(err)
	}
	// Create dead rows by deleting 12000.
	if _, err := st.Pool().Exec(ctx, `delete from pod_resumes where id in (select id from pod_resumes order by id limit 12000)`); err != nil {
		t.Fatal(err)
	}
	// Skip ANALYZE so the dead rows stay in the heap for the index build, as production's do.
	// Read heap size and dead-row count directly from pg_class and pg_stat_user_tables.
	// Verify sizes.
	for _, table := range []string{"pod_resumes", "project_pause_pod_holds", "project_pauses"} {
		var heapBytes, liveTup, deadTup int64
		if err := st.Pool().QueryRow(ctx, fmt.Sprintf(
			`select pg_relation_size('%s'), s.n_live_tup, s.n_dead_tup
			 from pg_stat_user_tables s where s.relname = '%s'`, table, table)).Scan(&heapBytes, &liveTup, &deadTup); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: heap %d bytes, %d live, %d dead", table, heapBytes, liveTup, deadTup)
	}

	// Drop the indexes this migration created so we can time building them from scratch.
	for _, idx := range []string{"pause_holds_recent_end", "pause_holds_pause_issue", "pause_resumes_issue", "pause_resumes_late", "pauses_latest_end"} {
		if _, err := st.Pool().Exec(ctx, "drop index if exists "+idx); err != nil {
			t.Fatal(err)
		}
	}

	// Time the five CREATE INDEX statements in one transaction, as st.Migrate does.
	indexes := []string{
		"create index pause_holds_recent_end on project_pause_pod_holds (project, ended_at) where ended_at is not null",
		"create index pause_holds_pause_issue on project_pause_pod_holds (pause_id, issue)",
		"create index pause_resumes_issue on pod_resumes (project, issue) where pause_id is not null",
		"create index pause_resumes_late on pod_resumes (project, clock_at) where pause_id is not null",
		"create index pauses_latest_end on project_pauses (project, ended_at desc, id) where ended_at is not null",
	}
	start := time.Now()
	tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, ddl := range indexes {
		s := time.Now()
		if _, err := tx.Exec(ctx, ddl); err != nil {
			tx.Rollback(ctx)
			t.Fatal(err)
		}
		t.Logf("  %s: %s", ddl[:60], time.Since(s))
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	total := time.Since(start)
	t.Logf("migration transaction total: %s (boot budget: 30s)", total)
	if total > 25*time.Second {
		t.Errorf("migration took %s, which exceeds the 25s safety margin of the 30s boot budget", total)
	}
}
