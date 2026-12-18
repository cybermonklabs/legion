package store

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// The minute sweeps' read of the project's live claims (LiveClaims) goes through claims_live from
// the first sweep after 20261205105245_claims_reads and 20261218160511_claims_over, not only once
// the table is analyzed again. A deployed claims table keeps the statistics of its columns from
// before the migrations and has none of the column over that claims_over adds, and autovacuum
// analyzes it again only after a tenth of its rows change. Until then the planner guesses half the
// claims live and reads every claim of the table in token order through claims_pkey. The store here
// has the shape of a deployed one: 13,500 claims of one project, 2,000 of them live and the rest
// retired claims of done issues, analyzed before the migrations, and nothing analyzes it after.
func TestTheLiveReadGoesThroughClaimsLiveRightAfterTheMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn, st := beforeClaimsReads(t)
	if _, err := st.pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select format('legion-legion-legion-%s-implementer', n), 'legion', 'LEGION-' || ((n - 1) / 100 * 100 + 1), 'LEGION-' || n,
			'implementer', 1, 'ses-' || n, '', case when n <= 2000 then 'queued' else 'retired' end, 0, 0, 0, 0
		from generate_series(1, 13500) as n`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		select 'LEGION-' || n, 'LEGION-' || ((n - 1) / 100 * 100 + 1), 'LEGION', 'issue ' || n, 'done', 1, 'done', 'r' || n, 1
		from generate_series(2001, 13500) as n`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, "analyze claims"); err != nil {
		t.Fatal(err)
	}
	migrateThrough(t, st, claimsReadsVersion)
	migrateThrough(t, st, claimsOverVersion)

	meter := pgplan.New(t, "claims")
	read := meteredStore(t, dsn, meter)
	live, err := read.LiveClaims(ctx, "legion")
	if err != nil {
		t.Fatal(err)
	}
	if len(live) != 2000 {
		t.Fatalf("LiveClaims answered %d claims, want the 2,000 live ones", len(live))
	}
	sent := meter.Statements()
	if len(sent) != 1 || len(sent[0].Measured) != 2 {
		t.Fatalf("LiveClaims sent %d statements that read claims, want one measured in both plan forms", len(sent))
	}
	for _, measured := range sent[0].Measured {
		var indexes []string
		for _, scan := range pgplan.IndexScans(t, measured.Plan, "claims") {
			indexes = append(indexes, scan.Index)
		}
		if !slices.Contains(indexes, "claims_live") || len(pgplan.SeqScans(t, measured.Plan, "claims")) > 0 {
			t.Errorf("LiveClaims right after the migration, %s plan: reads claims through %v, want claims_live and no sequential scan:\n%s",
				measured.Form, indexes, pgplan.Outline(t, measured.Plan))
		}
	}
}
