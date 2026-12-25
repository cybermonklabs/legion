package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

func TestEveryClaimLookupReadsByAnIndex(t *testing.T) {
	t.Parallel()
	f := newPlanFixture(t, pgplan.HistoryFixture, `
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
select 'LEGION-'||n, 'LEGION-'||n, 'LEGION', 'cleaned up', 'done', 0, 'done', n::text, 0
from generate_series(1000,1049) n on conflict (key) do nothing;
insert into tree_lifecycles (project, tree, epoch, authority, cleanup_started, cleanup_confirmed_at)
select 'legion', 'LEGION-'||n, 1, 'workflow', true, now() - interval '1 hour'
from generate_series(1000,1049) n on conflict do nothing;
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
select 'LEGION-'||n, 'LEGION-'||n, 'LEGION', 'closed', 'done', 0, 'done', n::text, 0
from generate_series(20000,24999) n on conflict (key) do nothing;
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
 ('LEGION-1','LEGION-1','LEGION','open','implementing',0,'in_progress','1',0),
 ('LEGION-2','LEGION-2','LEGION','left','done',0,'done','2',0);
insert into tree_lifecycles (project, tree, epoch, authority) values ('legion', 'LEGION-2', 1, 'workflow') on conflict do nothing;
insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
 ('live','legion','LEGION-1','LEGION-1','architect',0,'','','idle',0,0,0,0),
 ('over','legion','LEGION-2','LEGION-2','tester',0,'','','queued',0,0,0,0);
analyze claims; analyze issues`)
	ctx := context.Background()
	now := time.Now().UTC()
	for name, run := range map[string]func() error{
		"shown": func() error { _, err := f.st.ShownClaims(ctx, "legion", "LEGION", now); return err },
		"page":  func() error { _, _, err := f.st.ShownClaimsPage(ctx, "legion", "LEGION", now, "", 1); return err },
		"recorded sessions": func() error {
			return f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				_, _, _, err := recordedNames(ctx, tx, "legion", "LEGION", now)
				return err
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			f.meter.Reset()
			if err := run(); err != nil {
				t.Fatal(err)
			}
			statements := f.meter.Statements()
			if len(statements) != 1 || len(statements[0].Measured) != 2 {
				t.Fatalf("captured %d statements; want one with generic and custom plans", len(statements))
			}
			for _, measured := range statements[0].Measured {
				if measured.RowsRead > 5 || measured.HeapRowsFetched > 5 {
					t.Errorf("%s plan read %d claims and fetched %d heap rows, want at most 5",
						measured.Form, measured.RowsRead, measured.HeapRowsFetched)
				}
				for _, relation := range []string{"claims", "issues"} {
					if scans := pgplan.SeqScans(t, measured.Plan, relation); len(scans) != 0 {
						t.Errorf("%s plan scans %s sequentially: %v\n%s", measured.Form, relation, scans, pgplan.Outline(t, measured.Plan))
					}
				}
				claimScans := pgplan.IndexScans(t, measured.Plan, "claims")
				if len(claimScans) == 0 {
					t.Errorf("%s plan did not enumerate any claims index scans", measured.Form)
				}
				for _, scan := range claimScans {
					if (scan.Index != "claims_live" && scan.Index != "claims_tree" && scan.Index != "claims_issue" && scan.Index != "claims_issue_lifecycle" && scan.Index != "claims_pkey") || !scan.HasIndexCond {
						t.Errorf("%s plan reads claims through an unbounded or unexpected index %s\n%s", measured.Form, scan.Index, pgplan.Outline(t, measured.Plan))
					}
				}
				issueScans := pgplan.IndexScans(t, measured.Plan, "issues")
				if len(issueScans) == 0 {
					t.Errorf("%s plan did not enumerate any issues index scans", measured.Form)
				}
				for _, scan := range issueScans {
					if (scan.Index != "issues_live" && scan.Index != "issues_pkey" && scan.Index != "issues_tree") || !scan.HasIndexCond {
						t.Errorf("%s plan reads issues via unexpected index %s", measured.Form, scan.Index)
					}
				}
			}
		})
	}
}
