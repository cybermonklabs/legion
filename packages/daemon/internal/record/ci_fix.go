package record

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// CIFixStart identifies the job read that decorates the queued task, not a second decision to fix.
type CIFixStart struct {
	Repo   string   `json:"repo"`
	Place  int      `json:"-"`
	Head   string   `json:"head"`
	Checks []string `json:"checks"`
}

type ciFixStartKey struct{}

func WithCIFixStart(ctx context.Context, f *CIFixStart) context.Context {
	return context.WithValue(ctx, ciFixStartKey{}, f)
}

func CIFixStarting(ctx context.Context) *CIFixStart {
	f, _ := ctx.Value(ciFixStartKey{}).(*CIFixStart)
	return f
}

func TaskCI(ctx context.Context, tx pgx.Tx, task TaskID) (head string, known bool, fix json.RawMessage, err error) {
	err = tx.QueryRow(ctx, `select ci_branch_head, ci_branch_pushed_at is not null, ci_fix
		from plan_tasks where issue = $1 and generation = $2 and task = $3`,
		task.Issue(), task.Generation(), task.String()).Scan(&head, &known, &fix)
	if err != nil {
		err = fmt.Errorf("read CI work of task %s of %s: %w", task.String(), task.Issue(), err)
	}
	return head, known, fix, err
}

func PutTaskCIFix(ctx context.Context, tx pgx.Tx, task TaskID, fix json.RawMessage) error {
	_, err := tx.Exec(ctx, `update plan_tasks set ci_fix = $4 where issue = $1 and generation = $2 and task = $3`,
		task.Issue(), task.Generation(), task.String(), fix)
	return err
}

// RecordTaskCIPush uses Dispatch's order for the same pushes: a newer clock
// wins, or at the same clock a push must extend the known, nondeleted head.
// An empty after is a tombstone, and keeps its clock after deletion.
func RecordTaskCIPush(ctx context.Context, tx pgx.Tx, issue Issue, branch, before, after string, pushedAt time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `update plan_tasks set ci_branch_head = $5, ci_branch_pushed_at = $6
		where issue = $1 and generation = $2 and state in ('running', 'passed')
		and (branch = $3 or (branch = '' and $3 = 'legion/' || issue))
		and (ci_branch_pushed_at is null or $6 > ci_branch_pushed_at
			or ($6 = ci_branch_pushed_at and ci_branch_head <> '' and ci_branch_head = $4 and ci_branch_head <> $5))`,
		issue.Key, issue.Generation, branch, before, after, pushedAt)
	changed := err == nil && tag.RowsAffected() != 0
	if changed {
		noteIssueWrite(ctx, issue.Key)
	}
	return changed, err
}

// TaskCIRefVersion fences a read against a push that arrives before it is applied.
type TaskCIRefVersion struct {
	Head string
	At   *time.Time
}

func TaskCIRef(ctx context.Context, tx pgx.Tx, task TaskID) (TaskCIRefVersion, error) {
	var held TaskCIRefVersion
	err := tx.QueryRow(ctx, `select ci_branch_head, ci_branch_pushed_at
		from plan_tasks where issue = $1 and generation = $2 and task = $3`,
		task.Issue(), task.Generation(), task.String()).Scan(&held.Head, &held.At)
	return held, err
}

// RecoverTaskCIRef uses the activity clock, and accepts an equal-clock move only
// when the exact ref confirmed it and no push changed the record during the read.
func RecoverTaskCIRef(ctx context.Context, tx pgx.Tx, task TaskID, branch string, held TaskCIRefVersion, head string, at time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `update plan_tasks set ci_branch_head = $7, ci_branch_pushed_at = $8
		where issue = $1 and generation = $2 and task = $3 and state in ('running', 'passed')
		  and (branch = $4 or (branch = '' and $4 = 'legion/' || issue))
		  and ci_branch_head = $5 and ci_branch_pushed_at is not distinct from $6
		  and (ci_branch_pushed_at is null or $8 >= ci_branch_pushed_at)
		  and ci_branch_head <> $7`, task.Issue(), task.Generation(), task.String(), branch, held.Head, held.At, head, at)
	changed := err == nil && tag.RowsAffected() != 0
	if changed {
		noteIssueWrite(ctx, task.Issue())
	}
	return changed, err
}

// CIFixRuns lets record readers recognize the fixed attempt without treating the
// primary task's phase as the phase served by that attempt.
func CIFixRuns(ctx context.Context, tx pgx.Tx, task TaskID, place int, entry int64) (bool, error) {
	var running bool
	err := tx.QueryRow(ctx, `select coalesce(ci_fix->>'endHead' is null and (ci_fix->>'place')::int = $4 and
		(ci_fix->>'entry')::bigint = $5, false) from plan_tasks where issue = $1 and generation = $2 and task = $3`,
		task.Issue(), task.Generation(), task.String(), place, entry).Scan(&running)
	return running, err
}

func CIFixHeads(ctx context.Context, tx pgx.Tx, task TaskID) (head, ended string, err error) {
	if task.zero() {
		return "", "", nil
	}
	err = tx.QueryRow(ctx, `select coalesce(ci_fix->>'head', ''), coalesce(ci_fix->>'endHead', '')
		from plan_tasks where issue = $1 and generation = $2 and task = $3`, task.Issue(), task.Generation(), task.String()).Scan(&head, &ended)
	return head, ended, err
}

type agentWorkingCopyKey struct{}

func WithAgentWorkingCopy(ctx context.Context) context.Context {
	return context.WithValue(ctx, agentWorkingCopyKey{}, true)
}

func AgentWorkingCopy(ctx context.Context) bool {
	on, _ := ctx.Value(agentWorkingCopyKey{}).(bool)
	return on
}

// CIFixStartOf carries the metadata request on a resend of the same repair.
func CIFixStartOf(ctx context.Context, tx pgx.Tx, task TaskID, place int, entry int64) (*CIFixStart, error) {
	if task.zero() || entry <= 0 {
		return nil, nil
	}
	var head string
	var checks []byte
	err := tx.QueryRow(ctx, `select ci_fix->>'head', ci_fix->'checks' from plan_tasks
		where issue = $1 and generation = $2 and task = $3 and ci_fix->>'endHead' is null
		and (ci_fix->>'place')::int = $4 and (ci_fix->>'entry')::bigint = $5`,
		task.Issue(), task.Generation(), task.String(), place, entry).Scan(&head, &checks)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	start := &CIFixStart{Head: head, Place: place}
	if err := json.Unmarshal(checks, &start.Checks); err != nil {
		return nil, err
	}
	return start, nil
}
