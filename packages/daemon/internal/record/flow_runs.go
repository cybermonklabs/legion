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

// FlowRunAt reads the one durable run that contained the given time. Two matching
// lifetimes are ambiguous even when only one is still open.
func (s *Postgres) FlowRunAt(ctx context.Context, tx pgx.Tx, issue Issue, at time.Time) (*FlowRun, error) {
	var run FlowRun
	err := tx.QueryRow(ctx, `select min(id), min(began_at), min(delivered_at) from flow_runs
		where project=$1 and issue=$2 and began_at <= $3 and (ended_at is null or $3 < ended_at)
		having count(*) = 1`, issue.Project, issue.Key, at).Scan(&run.ID, &run.BeganAt, &run.DeliveredAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read flow run of %s at %s: %w", issue.Key, at, err)
	}
	return &run, nil
}

// ObserveFlowMerge keeps the first observation backed by provider IDs or a verified merge, and the spelling clock used by older daemons.
func (s *Postgres) ObserveFlowMerge(ctx context.Context, tx pgx.Tx, project string, pr PullRequest, at time.Time) error {
	repositoryID, pullID := flowProviderIDs(pr)
	var recorded bool
	err := tx.QueryRow(ctx, `with backed as (
		insert into flow_merge_identity_observations (project, repo, number, issue, first_recorded_at, repository_id, pull_id, merge_sha)
		select $1, lower($2), $3, $4, $5, $6, $7, lower($8)
		where $7::bigint > 0 or $8::text <> ''
		on conflict do nothing returning 1
	), by_spelling as (
		insert into flow_merge_observations (project, repo, number, issue, first_recorded_at, repository_id, pull_id, merge_sha)
		values ($1, lower($2), $3, $4, $5, nullif($6, 0), nullif($7, 0), nullif(lower($8), ''))
		on conflict do nothing returning 1
	)
	select exists (select from backed) or exists (select from by_spelling)`,
		project, pr.Repo, pr.Number, pr.Issue, at, repositoryID, pullID, pr.MergeSHA).Scan(&recorded)
	if err != nil {
		return fmt.Errorf("record the first merge observation of %s#%d: %w", pr.Repo, pr.Number, err)
	}
	if recorded {
		noteRecordWrite(ctx)
	}
	return nil
}

// FlowMergeObservation uses the earliest supported clock. A historical row with no recorded merge keeps its spelling clock.
func (s *Postgres) FlowMergeObservation(ctx context.Context, tx pgx.Tx, project string, pr PullRequest, beganAt time.Time, otherRepo string) (legacy, observedInRun bool, err error) {
	repositoryID, pullID := flowProviderIDs(pr)
	err = tx.QueryRow(ctx, `with matching as (
		select repo, number, first_recorded_at from flow_merge_identity_observations
		where project=$1 and (
			($6::bigint > 0 and $7::bigint > 0 and (repository_id, pull_id)=($6, $7))
			or (issue=$9 and number=$3 and merge_sha=lower($8) and $8::text <> '' and ($7 <= 0 or pull_id=0))
		)
	)
	select first_recorded_at = '-infinity', first_recorded_at >= $4
	from (
		select first_recorded_at from matching
		union all
		select o.first_recorded_at from flow_merge_observations o
		where o.project=$1
		  and ($6 <= 0 or $7 <= 0 or o.pull_id is null or (o.repository_id, o.pull_id)=($6, $7))
		  and (o.merge_sha is null or $8='' or o.merge_sha=lower($8))
		  and ((o.repo in (lower($2), lower($5)) and o.number=$3)
		          or (o.repo, o.number) in (select repo, number from matching))
	) observations order by first_recorded_at limit 1`,
		project, pr.Repo, pr.Number, beganAt, otherRepo, repositoryID, pullID, pr.MergeSHA, pr.Issue).Scan(&legacy, &observedInRun)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("read the first merge observation of %s#%d: %w", pr.Repo, pr.Number, err)
	}
	return legacy, observedInRun, nil
}

// FlowMergeHasOtherProvider looks for positive evidence that the commit and number
// occur on more than one provider pull. All current observations are recorded before this read.
func (s *Postgres) FlowMergeHasOtherProvider(ctx context.Context, tx pgx.Tx, project string, pr PullRequest) (bool, error) {
	var other bool
	err := tx.QueryRow(ctx, `select exists (
		select from flow_merge_identity_observations
		where project=$1 and number=$2 and merge_sha=lower($3) and $3::text <> ''
		  and pull_id > 0 and (repository_id, pull_id)<>($4, $5)
	)`, project, pr.Number, pr.MergeSHA, pr.RepositoryID, pr.PullID).Scan(&other)
	if err != nil {
		return false, fmt.Errorf("read competing flow merge providers of %s#%d: %w", pr.Repo, pr.Number, err)
	}
	return other, nil
}

func flowProviderIDs(pr PullRequest) (repositoryID, pullID int64) {
	if !pr.HasProviderIdentity() {
		return 0, 0
	}
	return pr.RepositoryID, pr.PullID
}

const flowCreditAliases = `with spellings(repo) as (
		select lower($3::text) union select lower(repo) from unnest($5::text[]) as names(repo)
	), known_names as (
		select repo, number from flow_merge_identity_observations
		where project=$1 and repository_id=$6 and pull_id=$7 and pull_id > 0
	)`

// If both sides have IDs, only those IDs can identify a replay. For a missing
// pair, exact verified merge evidence takes precedence over spelling evidence.
const flowCreditExists = `exists (
		select from flow_runs earlier
		where earlier.project=$1 and earlier.issue=$2 and earlier.delivered_at is not null
		  and (
		    (earlier.delivery_pr_repository_id, earlier.delivery_pr_id)=($6, $7)
		    or (($7=0 or earlier.delivery_pr_id is null) and (
		      (earlier.delivery_pr_number=$4 and earlier.delivery_pr_merge=lower($8))
		      or ((earlier.delivery_pr_merge is null or $8='') and (
		        (earlier.delivery_pr_number=$4 and lower(earlier.delivery_pr_repo) in (select repo from spellings))
		        or (lower(earlier.delivery_pr_repo), earlier.delivery_pr_number) in (select repo, number from known_names)
		        or ($7=0 and exists (
		          select from flow_merge_identity_observations o
		          where o.project=$1 and (o.repository_id, o.pull_id)=(earlier.delivery_pr_repository_id, earlier.delivery_pr_id)
		            and o.number=$4 and o.repo in (select repo from spellings)
		        ))
		      ))
		    ))
		  )
	)`

func flowCreditArgs(issue Issue, pr PullRequest, otherRepos []string) []any {
	repositoryID, pullID := flowProviderIDs(pr)
	return []any{issue.Project, issue.Key, pr.Repo, pr.Number, otherRepos, repositoryID, pullID, pr.MergeSHA}
}

func (s *Postgres) FlowPullCredited(ctx context.Context, tx pgx.Tx, issue Issue, pr PullRequest, otherRepos ...string) (bool, error) {
	var credited bool
	err := tx.QueryRow(ctx, flowCreditAliases+` select `+flowCreditExists, flowCreditArgs(issue, pr, otherRepos)...).Scan(&credited)
	if err != nil {
		return false, fmt.Errorf("read flow credit of %s#%d: %w", pr.Repo, pr.Number, err)
	}
	return credited, nil
}

// DeliverFlowRun records the observation clock as the delivery credit. A provider
// merge time confines credit to that run's lifetime. Without one, the run must still be open.
func (s *Postgres) DeliverFlowRun(ctx context.Context, tx pgx.Tx, id int64, issue Issue, pr PullRequest, recordedAt time.Time, mergeAt *time.Time, otherRepos ...string) (bool, error) {
	args := append(flowCreditArgs(issue, pr, otherRepos), id, recordedAt, issue.Repo, mergeAt)
	tag, err := tx.Exec(ctx, flowCreditAliases+`
	update flow_runs r set delivered_at=$10, delivery_repo=$11, delivery_pr_repo=$3, delivery_pr_number=$4,
		delivery_pr_repository_id=nullif($6::bigint, 0), delivery_pr_id=nullif($7::bigint, 0),
		delivery_pr_merge=nullif(lower($8::text), '')
	where r.id=$9 and r.project=$1 and r.issue=$2 and r.delivered_at is null
	  and case when $12::timestamptz is null then r.ended_at is null
	           else r.began_at <= $12 and (r.ended_at is null or $12 < r.ended_at) end
	  and not `+flowCreditExists, args...)
	if err != nil {
		return false, fmt.Errorf("deliver flow run %d of %s: %w", id, issue.Key, err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	noteRecordWrite(ctx)
	return true, nil
}
