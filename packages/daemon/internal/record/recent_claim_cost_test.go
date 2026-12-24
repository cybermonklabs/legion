package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type recentCostProbe struct {
	pgx.Tx
	cost string
}

func (p *recentCostProbe) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := p.Tx.QueryRow(ctx, "show random_page_cost").Scan(&p.cost); err != nil {
		return nil, err
	}
	return p.Tx.Query(ctx, sql, args...)
}

func TestRecentClaimIssuesUsesCallersPlannerCost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	if _, err := st.Pool().Exec(ctx, `insert into claims
		(token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ('recent-live', 'legion', 'LEGION-9000', 'LEGION-9000', 'tester', 0, '', '', 'idle', 0,0,0,0)`); err != nil {
		t.Fatal(err)
	}
	inTx(t, st, func(tx pgx.Tx) {
		if _, err := tx.Exec(ctx, "set local random_page_cost = 4"); err != nil {
			t.Fatal(err)
		}
		probe := &recentCostProbe{Tx: tx}
		now := time.Now().UTC()
		issues, err := NewStore().RecentClaimIssues(ctx, probe, "LEGION", now.Add(-time.Hour), now)
		if err != nil {
			t.Fatal(err)
		}
		if len(issues) != 1 || issues[0] != "LEGION-9000" {
			t.Fatalf("issues = %v, want LEGION-9000", issues)
		}
		if probe.cost != "4" {
			t.Errorf("the recent-claims statement planned at random_page_cost=%q, want caller's 4", probe.cost)
		}
		var after string
		if err := tx.QueryRow(ctx, "show random_page_cost").Scan(&after); err != nil || after != "4" {
			t.Errorf("after the read random_page_cost=%q, err=%v; want 4", after, err)
		}
	})
}
