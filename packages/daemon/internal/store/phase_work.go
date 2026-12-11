package store

import (
	"context"
	"fmt"
	"math"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ReadPhaseCompletion reads only the fields needed to judge a queued level-entry resume.
func ReadPhaseCompletion(ctx context.Context, pool *Pool, token claim.Token) (supervise.WorkRevision, supervise.PhaseCompletion, error) {
	var revision, completionRevision int64
	var completion supervise.PhaseCompletion
	err := pool.QueryRow(ctx, `select work_revision, completed_phase_session,
		completed_phase_generation, completed_phase_name, completed_phase_task,
		completed_phase_entry, completed_phase_revision from claims where token=$1`,
		string(token)).Scan(&revision, &completion.Session, &completion.Generation,
		&completion.Phase, &completion.PlanTask, &completion.Entry, &completionRevision)
	if err != nil {
		return 0, supervise.PhaseCompletion{}, fmt.Errorf("read completion of claim %s: %w", token, err)
	}
	completion.Revision = supervise.WorkRevision(completionRevision)
	return supervise.WorkRevision(revision), completion, nil
}

// upsertClaimAndWork writes ordinary claim fields, then the explicit work operations carried by
// this decision, under the same row lock and in the same transaction.
func upsertClaimAndWork(ctx context.Context, tx pgx.Tx, c supervise.Claim) error {
	if err := upsertClaim(ctx, tx, c); err != nil {
		return err
	}
	return advancePhaseWork(ctx, tx, c)
}

func advancePhaseWork(ctx context.Context, tx pgx.Tx, c supervise.Claim) error {
	advance := c.WorkAdvance
	if len(advance.IDs) == 0 {
		return nil
	}
	if uint64(advance.Base) > math.MaxInt64 || uint64(len(advance.IDs)) > math.MaxInt64-uint64(advance.Base) {
		return refusedRow(supervise.RuleBigintFit, "work revision of %s does not fit a bigint", c.Token)
	}
	if c.WorkRevision != advance.Base+supervise.WorkRevision(len(advance.IDs)) {
		return refusedRow(supervise.RuleWorkRevision, "work revision of %s does not match its pending operations", c.Token)
	}
	for i, id := range advance.IDs {
		if id == "" || slices.Contains(advance.IDs[:i], id) {
			return refusedRow(supervise.RuleWorkRevision, "work operation %d of %s is empty or duplicated", i, c.Token)
		}
	}
	var revision int64
	var last string
	if err := tx.QueryRow(ctx, `select work_revision, work_revision_op from claims where token=$1 for update`, string(c.Token)).Scan(&revision, &last); err != nil {
		return fmt.Errorf("read work revision of %s: %w", c.Token, err)
	}
	prefix := 0
	if last != "" {
		if i := slices.Index(advance.IDs, last); i >= 0 {
			prefix = i + 1
		}
	}
	if revision != int64(advance.Base)+int64(prefix) {
		return refusedRow(supervise.RuleWorkRevision, "work revision of %s is %d, want %d after %d operations", c.Token, revision, advance.Base, prefix)
	}
	if prefix == len(advance.IDs) {
		return nil
	}
	_, err := tx.Exec(ctx, `update claims set work_revision=$2, work_revision_op=$3,
		completed_phase_session='', completed_phase_generation=0, completed_phase_name='',
		completed_phase_task='', completed_phase_entry=0, completed_phase_revision=0 where token=$1`,
		string(c.Token), int64(advance.Base)+int64(len(advance.IDs)), advance.IDs[len(advance.IDs)-1])
	if err != nil {
		return fmt.Errorf("advance work revision of %s: %w", c.Token, err)
	}
	return nil
}

// lockCompletionTarget checks the actual registered session before an ordinary claim upsert can
// overwrite it. The row lock keeps that session and revision stable through the retirement.
func lockCompletionTarget(ctx context.Context, tx pgx.Tx, c supervise.Claim) error {
	completion := c.CompletionWrite
	if completion.Revision == 0 {
		return nil
	}
	var session string
	var revision int64
	if err := tx.QueryRow(ctx, `select session, work_revision from claims where token=$1 for update`, string(c.Token)).Scan(&session, &revision); err != nil {
		return fmt.Errorf("read completion target of %s: %w", c.Token, err)
	}
	if session == "" || session != completion.Session || uint64(revision) != uint64(completion.Revision) {
		return refusedRow(supervise.RuleWorkRevision, "completion of %s no longer matches its registered session and work revision", c.Token)
	}
	return nil
}

// writePhaseCompletion installs only the retirement's explicit proposal, at its current revision.
func writePhaseCompletion(ctx context.Context, tx pgx.Tx, c supervise.Claim) error {
	completion := c.CompletionWrite
	if completion.Revision == 0 {
		return nil
	}
	if uint64(completion.Revision) > math.MaxInt64 || completion.Generation > math.MaxInt64 {
		return refusedRow(supervise.RuleBigintFit, "completion revision or generation of %s does not fit a bigint", c.Token)
	}
	tag, err := tx.Exec(ctx, `update claims set completed_phase_session=$3, completed_phase_generation=$4,
		completed_phase_name=$5, completed_phase_task=$6, completed_phase_entry=$7, completed_phase_revision=$2
		where token=$1 and work_revision=$2 and session=$3`, string(c.Token), int64(completion.Revision),
		completion.Session, int64(completion.Generation), string(completion.Phase), completion.PlanTask, completion.Entry)
	if err != nil {
		return fmt.Errorf("write phase completion of %s: %w", c.Token, err)
	}
	if tag.RowsAffected() != 1 {
		return refusedRow(supervise.RuleWorkRevision, "completion of %s no longer matches work revision %d", c.Token, completion.Revision)
	}
	return nil
}
