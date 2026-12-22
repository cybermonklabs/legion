package workflow

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// backfillCompletionTimes runs the statements of migrations.PhaseCompletedAtBackfill on pool, as
// the migration runs them.
func backfillCompletionTimes(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == migrations.PhaseCompletedAtBackfill })
	if at < 0 {
		t.Fatalf("no embedded migration has the version %d", migrations.PhaseCompletedAtBackfill)
	}
	if _, err := pool.Exec(t.Context(), all[at].SQL); err != nil {
		t.Fatalf("run %d's statements: %v", migrations.PhaseCompletedAtBackfill, err)
	}
}

// writtenBeforeTheTime makes role's rows of key as a daemon older than 0026 left them: the
// completion they hold at the zero time, the role's entry raised at raised.
func writtenBeforeTheTime(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, raised time.Time) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update phases set completed_at = '0001-01-01 00:00:00+00', entry_raised_at = $3
		where issue = $1 and role = $2`, key, string(role), raised)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("write %s's %s rows as before 0026: %d rows, %v", key, role, tag.RowsAffected(), err)
	}
}

// A stored review completion keeps its verdict across the backfill. A later GitHub comment
// does not decide the round or repeat its stuck notice on either side of the migration.
func TestABackfilledReviewCompletionKeepsItsVerdict(t *testing.T) {
	t.Parallel()
	raised := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name       string
		backfilled bool
	}{
		{"the zero time, before the backfill", false},
		{"backfilled", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedMergeStateRound(t, pool, record.MergeStateBehind)
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
			report := reviewCompletion(t, pool, "LEGION-208", headOne, "pass")
			mustTake(t, "approval", apply("complete", report))
			if told := reviewStuckNotices(t, pool); len(told) != 1 {
				t.Fatalf("the approving completion told the architect %+v, want one notice", told)
			}
			writtenBeforeTheTime(t, pool, "LEGION-208", claim.RoleReviewer, raised)
			if tc.backfilled {
				backfillCompletionTimes(t, pool)
			}
			row := reviewerRow(t, pool)
			want := time.Time{}
			if tc.backfilled {
				want = time.UnixMilli(1)
			}
			if !row.CompletedAt.Equal(want) || row.Decision == nil || row.Decision.Head != headOne || row.Decision.State != "approved" {
				t.Fatalf("the reviewer's row = %+v, want its approval of %s with completion time %s", row, headOne, want)
			}
			mustTake(t, "GitHub comment", apply("comment", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, CommitID: headOne, State: "commented",
				Author: testReviewApp, Body: "one more thought", Submitted: submittedAt(report.Claim, headOne, report.Entry), SubmittedAt: raised.Add(5 * time.Second)}))
			if told := reviewStuckNotices(t, pool); len(told) != 1 {
				t.Fatalf("the GitHub comment changed the stuck notices to %+v, want only the original notice", told)
			}
		})
	}
}

// The boot's start of a merge no start of this release counted names the merger of this visit
// where the merger's entry was raised at or after the retro's completion (upgradedStart). The
// retro's completion is the implementer's row at the retro, an implementer's row of no step place.
// Before the backfill one a daemon older than 0026 wrote holds the zero time, so the merger's entry
// is this visit's, and the start is at its raise. The backfill keeps that: the row gets
// 1970-01-01T00:00:00.001Z. A time at the row's own raise, an hour after the merger's, would make
// the merger's entry an earlier visit's, with no moment.
func TestTheUpgradedMergeReadsABackfilledRetroAsTheZeroTime(t *testing.T) {
	t.Parallel()
	mergerRaised := stepClock.Add(-2 * time.Hour)
	for _, tc := range []struct {
		name       string
		backfilled bool
	}{
		{"the zero time, before the backfill", false},
		{"backfilled", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := stepEngine(nil)
			seedAt(t, pool, stepRoot(t, pool, phase.Merging), phase.Merging)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, HandoffCommit: "retro-head",
				HandoffRecord: "retro-1", HandoffVersion: 1})
			writtenBeforeTheTime(t, pool, "LEGION-208", claim.RoleImplementer, mergerRaised.Add(time.Hour))
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleMerger})
			releaseBeforeEntry(t, pool, "LEGION-208", claim.RoleMerger, 2, mergerRaised)
			if tc.backfilled {
				backfillCompletionTimes(t, pool)
				var completed time.Time
				if err := pool.QueryRow(t.Context(), `select completed_at from phases where issue = 'LEGION-208' and role = 'implementer'`).
					Scan(&completed); err != nil {
					t.Fatal(err)
				}
				if want := time.Date(1970, 1, 1, 0, 0, 0, int(time.Millisecond), time.UTC); !completed.Equal(want) {
					t.Errorf("the retro's row is completed at %s after the backfill, want %s", completed, want)
				}
			}
			issue := issueOf(t, pool, engine, "LEGION-208")
			var at time.Time
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				s, err := engine.standingScope(ctx, tx, issue)
				if err != nil {
					return err
				}
				step, ok := standingStep(s)
				if !ok {
					return fmt.Errorf("%s stands in no step, want its merge: the case's own premise", issue.Key)
				}
				_, at, err = engine.upgradedStart(ctx, tx, s, step)
				return err
			})
			if !at.Equal(mergerRaised) {
				t.Fatalf("the upgraded merge starts at %s, want the merger's raise %s: its entry is this visit's", at, mergerRaised)
			}
		})
	}
}
