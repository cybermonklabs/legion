package workflowstore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

// SelectedPlanVersion names the plan that the issue's tasks have now, with the version of its
// document. Both are empty for an issue with no plan, and the version is 0 for a plan with no document.
func (w *TaskWorkflow) SelectedPlanVersion() (id string, version int) {
	if w.Plan == nil {
		return "", 0
	}
	if w.Plan.Document != nil {
		version = w.Plan.Document.Version
	}
	return w.Plan.ID, version
}

// ReadTaskText reads the task text that a launch has, and answers an empty value for one that has none.
func ReadTaskText(ctx context.Context, q store.Queryer, issue, attempt string, launch int64) (report.SavedTaskText, error) {
	return readTaskText(ctx, q, "text", issue, attempt, launch)
}

// ReadTaskTextTimes reads when a launch's text was saved and first read, without the text.
func ReadTaskTextTimes(ctx context.Context, q store.Queryer, issue, attempt string, launch int64) (report.SavedTaskText, error) {
	return readTaskText(ctx, q, "''", issue, attempt, launch)
}

func readTaskText(ctx context.Context, q store.Queryer, text, issue, attempt string, launch int64) (report.SavedTaskText, error) {
	var saved report.SavedTaskText
	err := q.QueryRow(ctx, `select `+text+`, bound_at, read_at from workflow_launch_task_texts
		where issue_key = $1 and run_id = $2 and launch = $3`, issue, attempt, launch).Scan(&saved.Text, &saved.BoundAt, &saved.ReadAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return report.SavedTaskText{}, nil
	}
	return saved, err
}

// SaveTaskText saves the text of a launch that has none. The caller holds the issue's lock.
func SaveTaskText(ctx context.Context, tx pgx.Tx, issue, attempt string, launch int64, text report.TaskText) (report.SavedTaskText, error) {
	saved := report.SavedTaskText{Text: text.Text}
	err := tx.QueryRow(ctx, `insert into workflow_launch_task_texts (issue_key, run_id, launch, text, plan_id, plan_version)
		values ($1, $2, $3, $4, $5, $6) returning bound_at`, issue, attempt, launch, text.Text, text.PlanID, text.PlanVersion).Scan(&saved.BoundAt)
	return saved, err
}

// RecordTaskTextRead answers a launch's saved text and records the time of its first read. It
// answers pgx.ErrNoRows for a launch that has no text.
func RecordTaskTextRead(ctx context.Context, tx pgx.Tx, issue, attempt string, launch int64) (text string, readAt time.Time, err error) {
	err = tx.QueryRow(ctx, `update workflow_launch_task_texts set read_at = coalesce(read_at, now())
		where issue_key = $1 and run_id = $2 and launch = $3 returning text, read_at`, issue, attempt, launch).Scan(&text, &readAt)
	return text, readAt, err
}

// SessionTaskLaunch is one task launch that is bound to a session. BoundAt is when Dispatch saved its
// text, and nil for a launch that has none. Reported says that a report of this launch stands.
type SessionTaskLaunch struct {
	Issue, Attempt string
	Number         int64
	BindingID      string
	Retired        bool
	Reported       bool
	BoundAt        *time.Time
	WorkerKey      *string
	TeamProject    string
}

// SessionTaskLaunches lists the task launches of a session in the order in which its worker is to read
// them: first those whose text it has read, the earliest read first, then the others by the time at
// which Dispatch saved their text.
func SessionTaskLaunches(ctx context.Context, q store.Queryer, session string) ([]SessionTaskLaunch, error) {
	rows, err := q.Query(ctx, `select l.issue_key, l.run_id::text, l.launch, l.binding_id::text, l.retired,
			exists (select from workflow_run_reports r
				where r.issue_key = l.issue_key and r.run_id = l.run_id and r.launch = l.launch and r.state <> 'returned'),
			t.bound_at, l.worker_key_thumbprint, coalesce(a.team_project, '')
		from workflow_run_launches l
		left join workflow_launch_task_texts t using (issue_key, run_id, launch)
		left join workflow_task_attempts a on a.issue_key = l.issue_key and a.id = l.run_id
		where l.session = $1 and l.session <> '' and l.kind = 'task'
		order by t.read_at nulls last, t.bound_at nulls last, l.issue_key, l.run_id, l.launch`, session)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[SessionTaskLaunch])
}
