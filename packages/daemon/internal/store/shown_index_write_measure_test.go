package store

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// TestClaimIndexWriteCostsAtTenTimesProduction measures the same real upsert on
// private copies with both, either, and neither candidate index present.
func TestClaimIndexWriteCostsAtTenTimesProduction(t *testing.T) {
	if os.Getenv("LEGION_CLAIMS_MEASURE") == "" {
		t.Skip("set LEGION_CLAIMS_MEASURE to seed the production-scale fixture")
	}
	ctx := context.Background()
	source, seeded, counts := seededBeforeClaimsReads(t, measuredSeed)
	migrateThrough(t, seeded, shownClaimsVersion)
	// The covering index is an experiment, not part of the migration.
	if _, err := seeded.pool.Exec(ctx, `create index claims_live_cover on claims (project, issue collate "C")
		include (token, session, session_file, abandoned_session, updated_at, state, suspended_by) where not retired`); err != nil {
		t.Fatal(err)
	}
	vacuumMeasuredClaims(t, seeded)
	seeded.Close()
	for _, variant := range []struct {
		name string
		drop []string
	}{
		{"both", nil},
		{"without_cover", []string{"claims_live_cover"}},
		{"without_issue_lifecycle", []string{"claims_issue_lifecycle"}},
		{"neither", []string{"claims_live_cover", "claims_issue_lifecycle"}},
	} {
		t.Run(variant.name, func(t *testing.T) {
			dsn := pgplan.Copy(t, source)
			st, err := Open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			for _, index := range variant.drop {
				if _, err := st.pool.Exec(ctx, "drop index "+index); err != nil {
					t.Fatal(err)
				}
			}
			for _, index := range []string{"claims_live_cover", "claims_issue_lifecycle"} {
				var present bool
				if err := st.pool.QueryRow(ctx, "select to_regclass($1) is not null", index).Scan(&present); err != nil {
					t.Fatal(err)
				}
				want := true
				for _, dropped := range variant.drop {
					if dropped == index {
						want = false
					}
				}
				if present != want {
					t.Fatalf("index %s present=%t, want %t", index, present, want)
				}
			}
			st.Close()
			meter := pgplan.New(t, "claims", writesOnCopiesOf(dsn))
			traced := meteredStore(t, pgplan.Copy(t, dsn), meter)
			err = Transact(ctx, traced.pool, func(ctx context.Context, tx pgx.Tx) error {
				c, err := ClaimTx(ctx, tx, claim.Token("legion-alpha-alpha-7-implementer"))
				if err != nil {
					return err
				}
				meter.Reset()
				c.State = supervise.StateWorking
				return upsertClaim(ctx, tx, c)
			})
			if err != nil {
				t.Fatal(err)
			}
			statements := meter.Statements()
			if len(statements) != 1 || len(statements[0].Measured) != 2 {
				t.Fatalf("got %d claim statements, want one measured in both plan forms", len(statements))
			}
			for _, measured := range statements[0].Measured {
				blocks := pgplan.SharedBlocks(t, measured.Plan)
				t.Logf("%s %s on %d claims (%d live): hits=%d reads=%d total=%d elapsed_ms=%.3f", variant.name, measured.Form, counts[0], counts[1], blocks.Hit, blocks.Read, blocks.Hit+blocks.Read, measured.ExecutionTime)
			}
			traced.Close()
		})
	}
}
