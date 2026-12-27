package store

import (
	"context"
	"errors"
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

func lockCompletionTarget(ctx context.Context, tx pgx.Tx, c *supervise.Claim) error {
	completion := c.CompletionWrite
	if completion.Revision == 0 {
		return nil
	}
	var session string
	var revision int64
	if err := tx.QueryRow(ctx, `select session, work_revision from claims where token=$1 for update`, string(c.Token)).Scan(&session, &revision); err != nil {
		return fmt.Errorf("read completion target of %s: %w", c.Token, err)
	}
	if session == "" || session != c.Session || session != completion.Session || uint64(revision) != uint64(completion.Revision) {
		c.CompletionWrite = supervise.PhaseCompletion{}
	}
	return nil
}

func writePhaseCompletion(ctx context.Context, tx pgx.Tx, c supervise.Claim) error {
	completion := c.CompletionWrite
	if completion.Revision == 0 {
		return nil
	}
	if uint64(completion.Revision) > math.MaxInt64 || completion.Generation > math.MaxInt64 {
		return refusedRow(supervise.RuleBigintFit, "completion revision or generation of %s does not fit a bigint", c.Token)
	}
	_, err := tx.Exec(ctx, `update claims set completed_phase_session=$3, completed_phase_generation=$4,
		completed_phase_name=$5, completed_phase_task=$6, completed_phase_entry=$7, completed_phase_revision=$2
		where token=$1 and work_revision=$2 and session=$3`, string(c.Token), int64(completion.Revision),
		completion.Session, int64(completion.Generation), string(completion.Phase), completion.PlanTask, completion.Entry)
	if err != nil {
		return fmt.Errorf("write phase completion of %s: %w", c.Token, err)
	}
	return nil
}

func ReadClaimForUpdate(ctx context.Context, tx pgx.Tx, token claim.Token) (supervise.Claim, error) {
	return scanClaim(tx.QueryRow(ctx, claimSelect+` where c.token=$1 for update of c`, string(token)))
}

func restoreRetiredCompletion(ctx context.Context, tx pgx.Tx, c supervise.Claim, deliveryID string) error {
	restore := c.RetirementRestore
	landed, err := ReadClaimForUpdate(ctx, tx, c.Token)
	if errors.Is(err, pgx.ErrNoRows) {
		return supervise.ErrRetirementMoved
	}
	if err != nil {
		return fmt.Errorf("read the retired claim %s: %w", c.Token, err)
	}
	if landed.Session != c.Session || landed.Generation != c.Generation ||
		landed.WorkRevision != c.WorkRevision || landed.WorkRevisionOp != c.WorkRevisionOp {
		return supervise.ErrRetirementMoved
	}
	if landed.Pending != nil && (!restore.Owed || landed.Pending.ID != deliveryID) {
		return supervise.ErrRetirementMoved
	}
	if landed.CompletedPhase != restore.After && !(restore.Owed && landed.CompletedPhase == restore.Before) {
		return supervise.ErrRetirementMoved
	}
	if landed.CompletedPhase == restore.Before {
		return nil
	}
	before := restore.Before
	_, err = tx.Exec(ctx, `update claims set completed_phase_session=$2, completed_phase_generation=$3,
		completed_phase_name=$4, completed_phase_task=$5, completed_phase_entry=$6, completed_phase_revision=$7
		where token=$1`, string(c.Token), before.Session, int64(before.Generation),
		string(before.Phase), before.PlanTask, before.Entry, int64(before.Revision))
	if err != nil {
		return fmt.Errorf("restore the prior completion of %s: %w", c.Token, err)
	}
	return nil
}
