package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// measureSparseRecency uses a separate copy of the ten-times fixture, leaving the two comparison
// seeds unchanged. It keeps 100 retired claims recent and checks the actual custom plan.
func measureSparseRecency(t *testing.T, ctx context.Context, template string) []pgplan.Measurement {
	t.Helper()
	dsn := pgplan.Copy(t, template)
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.pool.Exec(ctx, `update claims set updated_at = now() - interval '9 days'
		where retired and token not in (select token from claim_retired_writes order by token limit 100)`); err != nil {
		t.Fatalf("age the sparse-recency fixture: %v", err)
	}
	if _, err := st.pool.Exec(ctx, "vacuum (analyze) claims"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, "vacuum (analyze) claim_retired_writes"); err != nil {
		t.Fatal(err)
	}
	var recent int
	if err := st.pool.QueryRow(ctx, `select count(*) from claim_retired_writes where written_at >= now() - interval '1 hour'`).Scan(&recent); err != nil {
		t.Fatal(err)
	}
	if recent != 100 {
		t.Fatalf("sparse-recency fixture has %d recent retired claims, want 100", recent)
	}
	meter := pgplan.New(t, "claims")
	var issues []string
	err = Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issues, err = record.NewStore().RecentClaimIssues(ctx, meter.Tx(tx), "ALPHA", time.Now().Add(-time.Hour), time.Now())
		return err
	})
	if err != nil || len(issues) == 0 {
		t.Fatalf("sparse-recency read returned %d issues, err=%v", len(issues), err)
	}
	statements := meter.Statements()
	if len(statements) != 1 || len(statements[0].Measured) != 2 {
		t.Fatalf("sparse-recency read produced %d measured statements, want one with both plans", len(statements))
	}
	custom := false
	for _, measured := range statements[0].Measured {
		if measured.Form != pgplan.Custom {
			continue
		}
		custom = true
		if scans := pgplan.SeqScans(t, measured.Plan, "claims"); len(scans) != 0 {
			t.Errorf("sparse custom plan scans claims sequentially: %v\n%s", scans, pgplan.Outline(t, measured.Plan))
		}
		if scans := pgplan.SeqScans(t, measured.Plan, "claim_retired_writes"); len(scans) != 0 {
			t.Errorf("sparse custom plan scans retired writes sequentially: %v\n%s", scans, pgplan.Outline(t, measured.Plan))
		}
		index := slices.ContainsFunc(pgplan.IndexScans(t, measured.Plan, "claim_retired_writes"), func(scan pgplan.Node) bool {
			return scan.Index == "claim_retired_writes_written_at" && scan.HasIndexCond && strings.Contains(scan.IndexCond, "written_at") && strings.Contains(scan.IndexCond, ">=")
		})
		point := slices.ContainsFunc(pgplan.IndexScans(t, measured.Plan, "claims"), func(scan pgplan.Node) bool {
			return scan.Index == "claims_pkey" && scan.HasIndexCond && strings.Contains(scan.IndexCond, "token")
		})
		if !index || !point {
			t.Errorf("sparse custom plan has time index=%t, token lookup=%t\n%s", index, point, pgplan.Outline(t, measured.Plan))
		}
	}
	if !custom {
		t.Fatal("the sparse-recency fixture has no custom plan")
	}
	return statements[0].Measured
}
