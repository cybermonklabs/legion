package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

func (s *Postgres) OpenFlowRun(ctx context.Context, tx pgx.Tx, issue Issue, at time.Time, by string, holdsSlot bool) error {
	begun := holdsSlot || issue.ReleasedForWaitAt != nil || issue.CarriesRun()
	tag, err := tx.Exec(ctx, `insert into flow_runs (project, issue, began_at, began_by)
		select $1, $2, $3, $4
		where exists (select 1 from flow_runs where project=$1 and issue=$2 and ended_at is not null)
		   or (not $5 and not exists (select 1 from run_retros where issue=$2 and generation=$6))
		on conflict (project, issue) where ended_at is null do nothing`,
		issue.Project, issue.Key, at, by, begun, int64(issue.Generation))
	if err != nil {
		return fmt.Errorf("open flow run of %s: %w", issue.Key, err)
	}
	if tag.RowsAffected() != 0 {
		noteRecordWrite(ctx)
	}
	return nil
}

func (s *Postgres) EndFlowRun(ctx context.Context, tx pgx.Tx, issue Issue, at time.Time, by string) error {
	tag, err := tx.Exec(ctx, `update flow_runs set ended_at=$3, ended_by=$4
		where project=$1 and issue=$2 and ended_at is null`, issue.Project, issue.Key, at, by)
	if err != nil {
		return fmt.Errorf("end flow run of %s: %w", issue.Key, err)
	}
	if tag.RowsAffected() != 0 {
		noteRecordWrite(ctx)
	}
	return nil
}

func (s *Postgres) EndTreeFlowRuns(ctx context.Context, tx pgx.Tx, root Issue, at time.Time, by string) error {
	tag, err := tx.Exec(ctx, `update flow_runs r set ended_at=$3, ended_by=$4
		from issues i where r.project=$1 and r.ended_at is null and i.key=r.issue and i.project=r.project and i.tree=$2`,
		root.Project, root.Tree, at, by)
	if err != nil {
		return fmt.Errorf("end flow runs of tree %s: %w", root.Tree, err)
	}
	if tag.RowsAffected() != 0 {
		noteRecordWrite(ctx)
	}
	return nil
}
