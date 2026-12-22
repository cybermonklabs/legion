package record

import (
	"context"
	"encoding/json"
	"fmt"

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

func TaskCI(ctx context.Context, tx pgx.Tx, task TaskID) (head string, fix json.RawMessage, err error) {
	err = tx.QueryRow(ctx, `select ci_branch_head, ci_fix from plan_tasks where issue = $1 and generation = $2 and task = $3`,
		task.Issue(), task.Generation(), task.String()).Scan(&head, &fix)
	if err != nil {
		err = fmt.Errorf("read CI work of task %s of %s: %w", task.String(), task.Issue(), err)
	}
	return head, fix, err
}

func PutTaskCIFix(ctx context.Context, tx pgx.Tx, task TaskID, fix json.RawMessage) error {
	_, err := tx.Exec(ctx, `update plan_tasks set ci_fix = $4 where issue = $1 and generation = $2 and task = $3`,
		task.Issue(), task.Generation(), task.String(), fix)
	return err
}

func RecordTaskCIPush(ctx context.Context, tx pgx.Tx, issue Issue, branch, before, after string) error {
	tag, err := tx.Exec(ctx, `update plan_tasks set ci_branch_head = $5
		where issue = $1 and generation = $2 and state in ('running', 'passed')
		and (branch = $3 or (branch = '' and $3 = 'legion/' || issue))
		and ci_branch_head in ('', $4) and ci_branch_head is distinct from $5`,
		issue.Key, issue.Generation, branch, before, after)
	if err == nil && tag.RowsAffected() > 0 {
		noteIssueWrite(ctx, issue.Key)
	}
	return err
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
