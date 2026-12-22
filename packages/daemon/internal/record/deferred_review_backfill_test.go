package record_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// A stuck review's wait is due once its reviewer's completion is 30 minutes old: the upgrade to
// technical-read points (migration 20261221055529) gives it a work point at its completion plus 30
// minutes. Before the backfill a completion a daemon older than 0026 wrote holds the zero time, so
// its wait is due at once. The backfill keeps that: the reviewer's row is no implementer's row at a
// step, so it gets 1970-01-01T00:00:00.001Z. A time at the row's raise, ten minutes before the
// sweep, would leave the wait undue for twenty minutes more.
func TestABackfilledStuckReviewIsDueAsTheZeroTimeIs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sweep := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	stuck := &ReviewDecision{DeferredStuck: &DeferredReviewStuck{Repo: "acme/widgets", Number: 86, Head: "head", HandoffRecord: "review", HandoffVersion: 1}}
	for _, tc := range []struct {
		name       string
		backfilled bool
	}{
		{"the zero time, before the backfill", false},
		{"backfilled", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			records := NewStore()
			issue := issueFixture("LEGION-410")
			issue.Phase, issue.Parent = phase.Reviewing, nil
			inTx(t, st, func(tx pgx.Tx) {
				putLine(t, tx, issue, "a", claim.RoleReviewer)
				seedAt(t, tx, issue, issue.Phase)
				must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: claim.RoleReviewer, Claim: "r410-a-1", StepTask: "a", StepPlace: 1,
					HandoffRecord: "review", HandoffVersion: 1, Decision: stuck}))
				_, err := tx.Exec(ctx, `update phases set entry_raised_at = $2 where issue = $1 and role = 'reviewer'`, issue.Key, sweep.Add(-10*time.Minute))
				must(t, err)
			})
			all, err := migrations.All()
			must(t, err)
			if tc.backfilled {
				at := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == migrations.PhaseCompletedAtBackfill })
				if at < 0 {
					t.Fatalf("no embedded migration has the version %d", migrations.PhaseCompletedAtBackfill)
				}
				_, err = st.Pool().Exec(ctx, all[at].SQL)
				must(t, err)
			}
			legacy := slices.IndexFunc(all, func(m migrations.Migration) bool {
				return strings.HasSuffix(m.Name, "_legacy_technical_reads.up.sql")
			})
			if legacy < 0 {
				t.Fatal("no embedded migration gives a legacy technical read its work point")
			}
			_, err = st.Pool().Exec(ctx, all[legacy].SQL, pgx.QueryExecModeSimpleProtocol)
			must(t, err)
			var due int64
			var next time.Time
			must(t, st.Pool().QueryRow(ctx, `select (payload->>'due')::bigint, next_at from outbox
				where issue = $1 and kind = 'core_point' and payload#>>'{obligation,kind}' = 'technical_read'`,
				issue.Key).Scan(&due, &next))
			if due > sweep.UnixMilli() || next.After(sweep) {
				t.Errorf("the reviewer's wait has its work point at %d (next at %s), want at or before the sweep %s: its wait is due",
					due, next, sweep)
			}
		})
	}
}
