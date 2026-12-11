package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// Each live issue has one live claim and no retired claim. The retired arm must
// not fetch those live claims again while testing the issues of the open tree.
func TestShownReadersDoNotRereadLiveClaimsAsRetired(t *testing.T) {
	t.Parallel()
	f := newPlanFixture(t, pgplan.HistoryFixture, `
update claims set updated_at = now() - interval '2 days' where retired;
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
select 'LEGION-'||n, 'LEGION-30000', 'LEGION', 'open', 'implementing', 1, 'in_progress', n::text, 0
from generate_series(30000,34999) n;
insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
select 'live-'||n, 'legion', 'LEGION-30000', 'LEGION-'||n, 'tester', 1, '', '', 'idle', 0,0,0,0
from generate_series(30000,34999) n;
analyze claims; analyze issues; analyze claim_retired_writes`)
	ctx := context.Background()
	now := time.Now().UTC()
	for name, read := range map[string]func(context.Context, pgx.Tx) error{
		"recorded names": func(ctx context.Context, tx pgx.Tx) error {
			_, _, _, err := recordedNames(ctx, tx, "legion", "LEGION", now)
			return err
		},
		"recent issues": func(ctx context.Context, tx pgx.Tx) error {
			_, err := record.NewStore().RecentClaimIssues(ctx, tx, "LEGION", now.Add(-time.Hour), now)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			f.meter.Reset()
			if err := f.inTx(ctx, read); err != nil {
				t.Fatal(err)
			}
			statements := f.meter.Statements()
			if len(statements) != 1 || len(statements[0].Measured) != 2 {
				t.Fatalf("measured %d claims statements, want one in both plan forms", len(statements))
			}
			for _, measured := range statements[0].Measured {
				if name == "recent issues" && measured.Form != pgplan.Custom {
					continue
				}
				if measured.RowsRead > 5100 {
					t.Errorf("%s plan read %d claim rows; want at most 5100 for 5000 live claims and no recent retired claims:\n%s", measured.Form, measured.RowsRead, pgplan.Outline(t, measured.Plan))
				}
			}
		})
	}
}
