package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// StoppedTaskBacklog is an issue whose run held tasks a release before stopped, at the generation
// of that run: migration 20261215174634 put each such task back at its place (running at an act,
// waiting at no act) and recorded it here, so the daemon's first boot of this release moves the
// issue to backlog (workflow's Engine.BacklogStoppedTasks) before any of those tasks starts. This
// release has no stopped task; backlog is the form a person's or an owner's stop takes in it.
type StoppedTaskBacklog struct {
	Issue      string
	Generation uint64
	Tasks      []string
}

// StoppedTaskBacklogs is each issue of project that migration 20261215174634 recorded and no boot
// has moved yet, in key order, with the tasks it recorded of it in task order.
func StoppedTaskBacklogs(ctx context.Context, tx pgx.Tx, project string) ([]StoppedTaskBacklog, error) {
	rows, err := tx.Query(ctx, `select b.issue, b.generation, array_agg(b.task order by b.task)
		from stopped_task_backlogs b join issues i on i.key = b.issue
		where i.project = $1 group by b.issue, b.generation order by b.issue, b.generation`, project)
	if err != nil {
		return nil, fmt.Errorf("read the issues of %s whose tasks a release before stopped: %w", project, err)
	}
	defer rows.Close()
	var backlogs []StoppedTaskBacklog
	for rows.Next() {
		var b StoppedTaskBacklog
		var generation int64
		if err := rows.Scan(&b.Issue, &generation, &b.Tasks); err != nil {
			return nil, fmt.Errorf("read an issue of %s whose tasks a release before stopped: %w", project, err)
		}
		b.Generation = uint64(generation)
		backlogs = append(backlogs, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the issues of %s whose tasks a release before stopped: %w", project, err)
	}
	return backlogs, nil
}

// DeleteStoppedTaskBacklog deletes what migration 20261215174634 recorded of issue, once the boot
// moved it to backlog or found nothing to move: so each issue is moved once.
func DeleteStoppedTaskBacklog(ctx context.Context, tx pgx.Tx, issue string) error {
	tag, err := tx.Exec(ctx, `delete from stopped_task_backlogs where issue = $1`, issue)
	if err != nil {
		return fmt.Errorf("delete the record of the stopped tasks of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}
