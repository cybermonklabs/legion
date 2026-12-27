package workflow

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

type seedOption bool

const withNoDispatchAnswer seedOption = true

func unanswered(opts []seedOption) bool {
	return slices.Contains(opts, withNoDispatchAnswer)
}

func seedAt(t *testing.T, pool *pgxpool.Pool, issue record.Issue, at phase.Phase, opts ...seedOption) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		seeded, err := recordtest.SeedAt(t.Context(), tx, record.NewStore(), issue, at)
		if err != nil {
			return err
		}
		if err := standsAsSeeded(t.Context(), tx, seeded); err != nil || unanswered(opts) {
			return err
		}
		return answerEligible(t.Context(), tx, issue)
	})
}

func answerEligible(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	project := issue.Project
	if project == "" {
		project = claim.ProjectOfKey(issue.Key)
	}
	if err := record.NewStore().PutDispatchIssue(ctx, tx, record.DispatchReading{Key: issue.Key, Project: project, Eligible: record.Carry(true)}); err != nil {
		return fmt.Errorf("give %s Dispatch's answer that it is eligible: %w", issue.Key, err)
	}
	return nil
}

func standsAsSeeded(ctx context.Context, tx pgx.Tx, seeded record.Issue) error {
	stored, err := record.NewStore().Plan(ctx, tx, seeded.Key, seeded.Generation)
	if err != nil {
		return err
	}
	at, hold := derivedStanding(seeded, walksOf(seeded.Key, stored))
	if at != seeded.Phase || (hold == nil) != (seeded.Hold == nil) || hold != nil && (hold.From != seeded.Hold.From || hold.Reason != seeded.Hold.Reason) {
		return fmt.Errorf("seed %s at %s, hold %+v: its rows put it at %s, hold %+v", seeded.Key, seeded.Phase, seeded.Hold, at, hold)
	}
	return nil
}

func standAsRows(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("stand %s where its rows put it: %v", key, err)
		}
		stored, err := records.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		at, hold := derivedStanding(*issue, walksOf(key, stored))
		return records.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: at, Hold: hold})
	})
}
