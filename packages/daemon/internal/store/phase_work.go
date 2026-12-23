package store

import (
	"context"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ReadPhaseCompletion reads only the fields needed to judge a queued level-entry resume.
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

// upsertClaimAndWork writes ordinary claim fields, then the explicit work operations carried by
// this decision, under the same row lock and in the same transaction.
func upsertClaimAndWork(ctx context.Context, tx pgx.Tx, c supervise.Claim) error {
	if err := upsertClaim(ctx, tx, c); err != nil {
		return err
	}
	if loc := c.TmuxStopOnWrite; loc != nil {
		if loc.Claim != c.Token || loc.Runtime != runtime.RuntimeTmux || loc.GitHubEnrollmentID == "" {
			return fmt.Errorf("claim %s has an invalid pending tmux stop", c.Token)
		}
		if err := loc.Validate(); err != nil {
			return fmt.Errorf("claim %s has an invalid pending tmux stop: %w", c.Token, err)
		}
		if _, err := tx.Exec(ctx, `insert into pending_tmux_stops (enrollment_id, project, locator)
			values($1, $2, $3::jsonb) on conflict (enrollment_id) do nothing`,
			loc.GitHubEnrollmentID, c.Project, loc); err != nil {
			return fmt.Errorf("record pending tmux stop for %s: %w", c.Token, err)
		}
	}
	return advancePhaseWork(ctx, tx, c)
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

// lockCompletionTarget checks the actual registered session before an ordinary claim upsert can
// overwrite it. The row lock keeps that session and revision stable through the retirement.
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

// writePhaseCompletion installs only the retirement's explicit proposal, at its current revision.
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
