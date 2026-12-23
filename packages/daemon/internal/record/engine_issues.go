package record

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// EngineIssue contains only the routing and lifecycle facts from Dispatch's engine feed.
type EngineIssue struct {
	IssueKey            string     `json:"issue_key"`
	Project             string     `json:"project"`
	Status              string     `json:"status"`
	Revision            int64      `json:"revision"`
	RunEpoch            int64      `json:"run_epoch"`
	Mode                string     `json:"mode"`
	ModeEpoch           int64      `json:"mode_epoch"`
	Legion              bool       `json:"legion"`
	ModeState           string     `json:"mode_state"`
	Eligible            bool       `json:"eligible"`
	EligibilityRevision int64      `json:"eligibility_revision"`
	CloseBasisHolds     bool       `json:"close_basis_holds"`
	BasisRevision       int64      `json:"basis_revision"`
	CreatedAt           *time.Time `json:"created_at,omitempty"`
	AppliedEventSeq     int64      `json:"applied_event_seq"`
}

// PutEngineIssue returns false for a replay or an event at an older issue revision, even
// when the latter was published with a greater event sequence.
func PutEngineIssue(ctx context.Context, tx pgx.Tx, issue EngineIssue) (bool, error) {
	return applyEngineIssue(ctx, tx, issue, engineIssueFields{status: &issue.Status, legion: &issue.Legion})
}

// ApplyEngineIssueStatus leaves the label fact alone. An initial status event need not
// have a corresponding label event yet.
func ApplyEngineIssueStatus(ctx context.Context, tx pgx.Tx, issue EngineIssue) (bool, error) {
	return applyEngineIssue(ctx, tx, issue, engineIssueFields{status: &issue.Status})
}

func ApplyEngineIssueLabels(ctx context.Context, tx pgx.Tx, issue EngineIssue) (bool, error) {
	return applyEngineIssue(ctx, tx, issue, engineIssueFields{legion: &issue.Legion})
}

func ApplyEngineIssueIdentity(ctx context.Context, tx pgx.Tx, issue EngineIssue) (bool, error) {
	return applyEngineIssue(ctx, tx, issue, engineIssueFields{})
}

func ApplyEngineIssueMode(ctx context.Context, tx pgx.Tx, issue EngineIssue) (bool, error) {
	return applyEngineIssue(ctx, tx, issue, engineIssueFields{modeState: &issue.ModeState})
}

func ApplyEngineIssueEligibility(ctx context.Context, tx pgx.Tx, issue EngineIssue) (bool, error) {
	return applyEngineIssue(ctx, tx, issue, engineIssueFields{eligible: &issue.Eligible, eligibilityRevision: &issue.EligibilityRevision})
}

func ApplyEngineIssueCloseBasis(ctx context.Context, tx pgx.Tx, issue EngineIssue) (bool, error) {
	return applyEngineIssue(ctx, tx, issue, engineIssueFields{closeBasisHolds: &issue.CloseBasisHolds, basisRevision: &issue.BasisRevision})
}

type engineIssueFields struct {
	status, modeState                  *string
	legion, eligible, closeBasisHolds  *bool
	eligibilityRevision, basisRevision *int64
}

func applyEngineIssue(ctx context.Context, tx pgx.Tx, issue EngineIssue, fields engineIssueFields) (bool, error) {
	tag, err := tx.Exec(ctx, `insert into engine_issues
		(issue_key, project, status, revision, run_epoch, mode, mode_epoch, legion, applied_event_seq,
			mode_state, eligible, eligibility_revision, close_basis_holds, basis_revision)
		values ($1, $2, coalesce($3::text, ''), $4, $5, $6, $7, coalesce($8::boolean, false), $9,
			coalesce($10::text, ''), coalesce($11::boolean, false), coalesce($12::bigint, 0),
			coalesce($13::boolean, false), coalesce($14::bigint, 0))
		on conflict (issue_key) do update set
		status = coalesce($3, engine_issues.status), revision = excluded.revision,
		run_epoch = excluded.run_epoch, mode = excluded.mode, mode_epoch = excluded.mode_epoch,
		legion = coalesce($8, engine_issues.legion), applied_event_seq = excluded.applied_event_seq,
		mode_state = coalesce($10, engine_issues.mode_state),
		eligible = case when $12 >= engine_issues.eligibility_revision then $11 else engine_issues.eligible end,
		eligibility_revision = greatest($12, engine_issues.eligibility_revision),
		close_basis_holds = case when $14 >= engine_issues.basis_revision then $13 else engine_issues.close_basis_holds end,
		basis_revision = greatest($14, engine_issues.basis_revision)
		where excluded.project = engine_issues.project
		  and excluded.revision >= engine_issues.revision
		  and excluded.applied_event_seq > engine_issues.applied_event_seq`,
		issue.IssueKey, issue.Project, fields.status, issue.Revision, issue.RunEpoch, issue.Mode, issue.ModeEpoch,
		fields.legion, issue.AppliedEventSeq, fields.modeState, fields.eligible, fields.eligibilityRevision, fields.closeBasisHolds, fields.basisRevision)
	return tag.RowsAffected() != 0, err
}

func ReadEngineIssue(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, key string) (EngineIssue, bool, error) {
	var issue EngineIssue
	err := db.QueryRow(ctx, `select issue_key, project, status, revision, run_epoch, mode,
		mode_epoch, legion, applied_event_seq, mode_state, eligible, eligibility_revision,
		close_basis_holds, basis_revision, created_at from engine_issues where issue_key = $1`, key).Scan(
		&issue.IssueKey, &issue.Project, &issue.Status, &issue.Revision, &issue.RunEpoch, &issue.Mode,
		&issue.ModeEpoch, &issue.Legion, &issue.AppliedEventSeq, &issue.ModeState, &issue.Eligible,
		&issue.EligibilityRevision, &issue.CloseBasisHolds, &issue.BasisRevision, &issue.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return EngineIssue{}, false, nil
	}
	return issue, err == nil, err
}

type EngineObligation struct {
	ID, IssueKey, State string
	OwedSince, Deadline *time.Time
	AppliedEventSeq     int64
}

func PutEngineObligation(ctx context.Context, tx pgx.Tx, obligation EngineObligation) (bool, error) {
	tag, err := tx.Exec(ctx, `insert into engine_obligations
		(obligation_id, issue_key, owed_since, deadline, state, applied_event_seq, first_open_event_seq)
		values ($1, $2, $3, $4, $5, $6::bigint, case when $5 = 'open' then $6::bigint end)
		on conflict (obligation_id) do update set
		owed_since = coalesce(excluded.owed_since, engine_obligations.owed_since),
		deadline = coalesce(excluded.deadline, engine_obligations.deadline),
		first_open_event_seq = coalesce(engine_obligations.first_open_event_seq, excluded.first_open_event_seq),
		state = excluded.state, applied_event_seq = excluded.applied_event_seq
		where excluded.issue_key = engine_obligations.issue_key
		  and excluded.applied_event_seq > engine_obligations.applied_event_seq`,
		obligation.ID, obligation.IssueKey, obligation.OwedSince, obligation.Deadline, obligation.State, obligation.AppliedEventSeq)
	return tag.RowsAffected() != 0, err
}

func EngineOwnsIssue(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, issue string) (bool, error) {
	var engine bool
	err := db.QueryRow(ctx, `select exists (select 1 from engine_issues where issue_key = $1 and mode = 'a2')`, issue).Scan(&engine)
	return engine, err
}

func EngineOwnedIssues(ctx context.Context, db interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, issues []string) (map[string]bool, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	rows, err := db.Query(ctx, `select issue_key from engine_issues where issue_key = any($1) and mode = 'a2'`, issues)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	owned := make(map[string]bool, len(ids))
	for _, id := range ids {
		owned[id] = true
	}
	return owned, nil
}

func EngineFeedCursor(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, project string) (int64, error) {
	var seq int64
	err := db.QueryRow(ctx, `select coalesce((select event_seq from engine_watermarks where project = $1), 0)`, project).Scan(&seq)
	return seq, err
}

func AdvanceEngineFeedCursor(ctx context.Context, tx pgx.Tx, project string, seq int64) error {
	_, err := tx.Exec(ctx, `insert into engine_watermarks(project, event_seq) values ($1, $2)
	on conflict (project) do update set event_seq = excluded.event_seq
	where excluded.event_seq > engine_watermarks.event_seq`, project, seq)
	return err
}
