package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

func (s *Postgres) OpenFlowRun(ctx context.Context, tx pgx.Tx, issue Issue, at time.Time, by string, holdsSlot bool) error {
	begun := holdsSlot || issue.ReleasedForWaitAt != nil || issue.CarriesRun()
	tag, err := tx.Exec(ctx, `insert into flow_runs (project, issue, began_at, began_by)
		select $1, $2, $3, $4
		where not exists (select 1 from flow_unseeded where project=$1 and issue=$2)
		  and ($4='resume'
		   or exists (select 1 from flow_runs where project=$1 and issue=$2 and ended_at is not null)
		   or exists (select 1 from flow_pre_record_ended where project=$1 and issue=$2)
		   or (not $5 and not exists (select 1 from run_retros where issue=$2 and generation=$6)))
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
	return s.forgetUnseededFlowRun(ctx, tx, issue, false, at)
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
	return s.forgetUnseededFlowRun(ctx, tx, root, true, at)
}

type FlowRun struct {
	ID           int64      `json:"id"`
	Issue        string     `json:"issue"`
	Repo         string     `json:"repo"`
	BeganAt      time.Time  `json:"admittedAt"`
	EndedAt      *time.Time `json:"endedAt"`
	DeliveredAt  *time.Time `json:"deliveredAt"`
	DeliveryRepo *string    `json:"deliveryRepo"`
}

func (s *Postgres) OpenFlowRunOf(ctx context.Context, tx pgx.Tx, issue Issue) (*FlowRun, error) {
	var run FlowRun
	err := tx.QueryRow(ctx, `select id, began_at, delivered_at from flow_runs
		where project=$1 and issue=$2 and ended_at is null`, issue.Project, issue.Key).Scan(&run.ID, &run.BeganAt, &run.DeliveredAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read open flow run of %s: %w", issue.Key, err)
	}
	return &run, nil
}

func (s *Postgres) ObserveFlowMerge(ctx context.Context, tx pgx.Tx, project string, pr PullRequest, at time.Time) error {
	tag, err := tx.Exec(ctx, `insert into flow_merge_observations (project, repo, number, issue, first_recorded_at)
		values ($1, lower($2), $3, $4, $5) on conflict do nothing`, project, pr.Repo, pr.Number, pr.Issue, at)
	if err != nil {
		return fmt.Errorf("record the first merge observation of %s#%d: %w", pr.Repo, pr.Number, err)
	}
	if tag.RowsAffected() != 0 {
		noteRecordWrite(ctx)
	}
	return nil
}

func (s *Postgres) FlowMergeObservation(ctx context.Context, tx pgx.Tx, project string, pr PullRequest, beganAt time.Time, otherRepo string) (legacy, observedInRun bool, err error) {
	err = tx.QueryRow(ctx, `select first_recorded_at = '-infinity', first_recorded_at >= $4 from flow_merge_observations
		where project=$1 and (repo=lower($2) or repo=lower($5)) and number=$3
		order by first_recorded_at limit 1`, project, pr.Repo, pr.Number, beganAt, otherRepo).Scan(&legacy, &observedInRun)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("read the first merge observation of %s#%d: %w", pr.Repo, pr.Number, err)
	}
	return legacy, observedInRun, nil
}

func (s *Postgres) DeliverFlowRun(ctx context.Context, tx pgx.Tx, id int64, issue Issue, pr PullRequest, at time.Time, otherRepo string) (bool, error) {
	tag, err := tx.Exec(ctx, `update flow_runs r set delivered_at=$3, delivery_repo=$4, delivery_pr_repo=$5, delivery_pr_number=$6
		where r.id=$1 and r.project=$2 and r.ended_at is null and r.delivered_at is null
		  and not exists (select 1 from flow_runs earlier
			where earlier.project=r.project and earlier.issue=r.issue and earlier.delivered_at is not null
			  and lower(earlier.delivery_pr_repo) in (lower($5), lower($7)) and earlier.delivery_pr_number=$6)`,
		id, issue.Project, at, issue.Repo, pr.Repo, pr.Number, otherRepo)
	if err != nil {
		return false, fmt.Errorf("deliver flow run %d of %s: %w", id, issue.Key, err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	noteRecordWrite(ctx)
	return true, nil
}
