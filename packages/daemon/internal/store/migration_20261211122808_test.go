package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const retiredRecencyVersion = 20261211122808

func TestRetiredRecencyBackfillsAndItsWayBackAllowsReapplication(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, retiredRecencyVersion-1)
	retired := tmuxClaim("legion-legion-legion-209-implementer")
	retired.State = supervise.StateRetired
	live := tmuxClaim("legion-legion-legion-210-tester")
	live.Issue, live.State, live.Role = "LEGION-210", supervise.StateIdle, "tester"
	old := tmuxClaim("legion-legion-legion-211-reviewer")
	old.Issue, old.State, old.Role = "LEGION-211", supervise.StateRetired, "reviewer"
	for _, c := range []supervise.Claim{retired, live, old} {
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.pool.Exec(ctx, `update claims set updated_at = case when token = $1 then now() - interval '9 days' else now() - interval '7 days' end`, old.Token); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		for _, tc := range []struct {
			token string
			want  bool
		}{{string(retired.Token), true}, {string(live.Token), false}, {string(old.Token), false}} {
			var found, equal bool
			if err := st.pool.QueryRow(ctx, `select r.token is not null, r.written_at is not distinct from c.updated_at
				from claims c left join claim_retired_writes r on r.token = c.token where c.token = $1`, tc.token).Scan(&found, &equal); err != nil {
				t.Fatal(err)
			}
			if found != tc.want || (found && !equal) {
				t.Errorf("claim %s: found=%t equal=%t, want found=%t and equality when found", tc.token, found, equal, tc.want)
			}
		}
	}
	migrateThrough(t, st, retiredRecencyVersion)
	check()
	if _, err := st.pool.Exec(ctx, wayBackOf(t, retiredRecencyVersion, "retired claim recency")); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	var table, trigger, function, index bool
	if err := st.pool.QueryRow(ctx, `select
		to_regclass('claim_retired_writes') is not null,
		exists(select 1 from pg_trigger where tgname in ('claims_retired_writes_insert', 'claims_retired_writes_update') and not tgisinternal),
		to_regprocedure('claims_sync_retired_writes()') is not null,
		to_regclass('claim_retired_writes_written_at') is not null`).Scan(&table, &trigger, &function, &index); err != nil {
		t.Fatal(err)
	}
	if table || trigger || function || index {
		t.Fatalf("way back left table=%t trigger=%t function=%t index=%t", table, trigger, function, index)
	}
	if _, err := st.pool.Exec(ctx, `update claims set updated_at = now() where token = $1`, retired.Token); err != nil {
		t.Fatal(err)
	}
	migrateThrough(t, st, retiredRecencyVersion)
	check()
}

func TestRetiredRecencyBackfillIncludesTheEightDayBoundary(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, retiredRecencyVersion-1)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	var sql string
	for _, migration := range all {
		if migration.Version == retiredRecencyVersion {
			sql = migration.SQL
		}
	}
	if sql == "" {
		t.Fatal("the retired-recency migration was not embedded")
	}
	tx, err := st.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `insert into claims
		(token, project, tree, issue, role, generation, session, session_file, state,
		 launch_failures, prompt_failures, prompt_retires, uncertain_streak, updated_at)
		values
		('boundary', 'legion', 'LEGION-1', 'LEGION-1', 'tester', 0, '', '', 'retired', 0, 0, 0, 0, now() - interval '8 days'),
		('inside', 'legion', 'LEGION-2', 'LEGION-2', 'tester', 0, '', '', 'retired', 0, 0, 0, 0, now() - interval '7 days'),
		('outside', 'legion', 'LEGION-3', 'LEGION-3', 'tester', 0, '', '', 'retired', 0, 0, 0, 0, now() - interval '8 days 1 microsecond')`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, sql); err != nil {
		t.Fatalf("apply the migration in the seed transaction: %v", err)
	}
	rows, err := tx.Query(ctx, `select token from claim_retired_writes order by token`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(got, []string{"boundary", "inside"}) {
		t.Fatalf("backfilled %v, err=%v; want boundary and inside", got, err)
	}
}
