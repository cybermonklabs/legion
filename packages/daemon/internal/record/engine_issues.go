package record

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// EngineIssue contains only the routing and lifecycle facts from Dispatch's engine feed.
type EngineIssue struct {
	IssueKey        string `json:"issue_key"`
	Project         string `json:"project"`
	Status          string `json:"status"`
	Revision        int64  `json:"revision"`
	RunEpoch        int64  `json:"run_epoch"`
	Mode            string `json:"mode"`
	ModeEpoch       int64  `json:"mode_epoch"`
	Legion          bool   `json:"legion"`
	AppliedEventSeq int64  `json:"applied_event_seq"`
}

// PutEngineIssue returns false for a replay or an event at an older issue revision, even
// when the latter was published with a greater event sequence.
func PutEngineIssue(ctx context.Context, tx pgx.Tx, issue EngineIssue) (bool, error) {
	return applyEngineIssue(ctx, tx, issue, &issue.Status, &issue.Legion)
}

// ApplyEngineIssueStatus leaves the label fact alone. An initial status event need not
// have a corresponding label event yet.
func ApplyEngineIssueStatus(ctx context.Context, tx pgx.Tx, issue EngineIssue) (bool, error) {
	return applyEngineIssue(ctx, tx, issue, &issue.Status, nil)
}

func ApplyEngineIssueLabels(ctx context.Context, tx pgx.Tx, issue EngineIssue) (bool, error) {
	return applyEngineIssue(ctx, tx, issue, nil, &issue.Legion)
}

func ApplyEngineIssueIdentity(ctx context.Context, tx pgx.Tx, issue EngineIssue) (bool, error) {
	return applyEngineIssue(ctx, tx, issue, nil, nil)
}

func applyEngineIssue(ctx context.Context, tx pgx.Tx, issue EngineIssue, status *string, legion *bool) (bool, error) {
	tag, err := tx.Exec(ctx, `insert into engine_issues
		(issue_key, project, status, revision, run_epoch, mode, mode_epoch, legion, applied_event_seq)
		values ($1, $2, coalesce($3::text, ''), $4, $5, $6, $7, coalesce($8::boolean, false), $9)
		on conflict (issue_key) do update set
		status = coalesce($3, engine_issues.status), revision = excluded.revision,
		run_epoch = excluded.run_epoch, mode = excluded.mode, mode_epoch = excluded.mode_epoch,
		legion = coalesce($8, engine_issues.legion), applied_event_seq = excluded.applied_event_seq
		where excluded.project = engine_issues.project
		  and excluded.revision >= engine_issues.revision
		  and excluded.applied_event_seq > engine_issues.applied_event_seq`,
		issue.IssueKey, issue.Project, status, issue.Revision, issue.RunEpoch, issue.Mode, issue.ModeEpoch, legion, issue.AppliedEventSeq)
	return tag.RowsAffected() != 0, err
}

func ObserveEngineIssue(ctx context.Context, tx pgx.Tx, issue EngineIssue) error {
	_, err := tx.Exec(ctx, `insert into engine_issues as held
		(issue_key, project, status, revision, run_epoch, mode, mode_epoch, legion, applied_event_seq)
		values ($1, $2, $3, $4, $5, $6, $7, $8, 0)
		on conflict (issue_key) do update set
		status = excluded.status, revision = excluded.revision, run_epoch = excluded.run_epoch,
		mode = excluded.mode, mode_epoch = excluded.mode_epoch, legion = excluded.legion
		where held.project = excluded.project and held.revision <= excluded.revision
		  and held.mode_epoch <= excluded.mode_epoch and held.run_epoch <= excluded.run_epoch
		  and (held.status, held.revision, held.run_epoch, held.mode, held.mode_epoch, held.legion)
		    is distinct from (excluded.status, excluded.revision, excluded.run_epoch, excluded.mode, excluded.mode_epoch, excluded.legion)`,
		issue.IssueKey, issue.Project, issue.Status, issue.Revision, issue.RunEpoch, issue.Mode, issue.ModeEpoch, issue.Legion)
	return err
}

func ReadEngineIssue(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, key string) (EngineIssue, bool, error) {
	var issue EngineIssue
	err := db.QueryRow(ctx, `select issue_key, project, status, revision, run_epoch, mode,
		mode_epoch, legion, applied_event_seq from engine_issues where issue_key = $1`, key).Scan(
		&issue.IssueKey, &issue.Project, &issue.Status, &issue.Revision, &issue.RunEpoch, &issue.Mode,
		&issue.ModeEpoch, &issue.Legion, &issue.AppliedEventSeq)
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
