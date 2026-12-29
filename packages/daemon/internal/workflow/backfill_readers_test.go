package workflow

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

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

func writtenBeforeTheTime(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, raised time.Time) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update phases set completed_at = '0001-01-01 00:00:00+00', entry_raised_at = $3
		where issue = $1 and role = $2`, key, string(role), raised)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("write %s's %s rows as before 0026: %d rows, %v", key, role, tag.RowsAffected(), err)
	}
}

func TestTheReviewersAnswerReadsABackfilledCompletionAsTheZeroTime(t *testing.T) {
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
			seedReviewOf(t, pool, headOne, "green")
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := applyFacts(t, pool, engine)
			if result := complete(t, pool, engine, "complete", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer,
				Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1}); result.Refusal != nil {
				t.Fatalf("the reviewer's completion was refused: %+v", result.Refusal)
			}
			writtenBeforeTheTime(t, pool, "LEGION-208", claim.RoleReviewer, raised)
			if tc.backfilled {
				backfillCompletionTimes(t, pool)
			}
			apply("comment", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, CommitID: headOne, State: "commented",
				Author: testReviewApp, Body: "one more thought", Submitted: reviewerSubmitted(""), SubmittedAt: raised.Add(5 * time.Second)})
			if told := reviewStuckNotices(t, pool); len(told) != 2 || told[1].Summary != "the reviewer's review" {
				t.Fatalf("the architect was told %+v, want the completion's notice and the reviewer's answer's", told)
			}
		})
	}
}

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
