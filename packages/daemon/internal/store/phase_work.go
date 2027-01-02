package store

import (
	"context"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func ReadPhaseCompletion(ctx context.Context, pool *Pool, token claim.Token) (supervise.WorkRevision, supervise.PhaseCompletion, error) {
	var revision, completionRevision int64
	var completion supervise.PhaseCompletion
	err := TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select work_revision, completed_phase_session,
			completed_phase_generation, completed_phase_name, completed_phase_task,
			completed_phase_entry, completed_phase_revision from claims where token=$1`,
			string(token)).Scan(&revision, &completion.Session, &completion.Generation,
			&completion.Phase, &completion.PlanTask, &completion.Entry, &completionRevision)
	})
	if err != nil {
		return 0, supervise.PhaseCompletion{}, fmt.Errorf("read completion of claim %s: %w", token, err)
	}
	completion.Revision = supervise.WorkRevision(completionRevision)
	return supervise.WorkRevision(revision), completion, nil
}

func upsertClaimAndWork(ctx context.Context, tx pgx.Tx, c supervise.Claim) (bool, error) {
	over, err := upsertClaim(ctx, tx, c)
	if err != nil {
		return false, err
	}
	return over, advancePhaseWork(ctx, tx, c)
}

func advancePhaseWork(ctx context.Context, tx pgx.Tx, c supervise.Claim) error {
	advance := c.WorkAdvance
	if len(advance.IDs) == 0 {
		return nil
	}
	var revision int64
	var last string
	if err := tx.QueryRow(ctx, `select work_revision, work_revision_op from claims where token=$1 for update`, string(c.Token)).Scan(&revision, &last); err != nil {
		return fmt.Errorf("read work revision of %s: %w", c.Token, err)
	}
	next, operation, changed, err := advance.Apply(supervise.WorkRevision(revision), last, c.WorkRevision)
	if err != nil {
		if err == supervise.ErrWorkAdvanceTooLarge {
			return refusedRow(supervise.RuleBigintFit, "work revision of %s does not fit a bigint", c.Token)
		}
		return refusedRow(supervise.RuleWorkRevision, "work revision of %s is invalid: %v", c.Token, err)
	}
	if !changed {
		return nil
	}
	_, err = tx.Exec(ctx, `update claims set work_revision=$2, work_revision_op=$3,
		completed_phase_session='', completed_phase_generation=0, completed_phase_name='',
		completed_phase_task='', completed_phase_entry=0, completed_phase_revision=0 where token=$1`,
		string(c.Token), int64(next), operation)
	if err != nil {
		return fmt.Errorf("advance work revision of %s: %w", c.Token, err)
	}
	return nil
}
