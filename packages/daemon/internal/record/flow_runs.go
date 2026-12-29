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

// Both readers bind project and the current provider pair as $1, $2, and $3.
const flowHasCompetingProvider = `exists (
	select from flow_merge_identity_observations provider
	where provider.project=$1 and provider.number=evidence.number
	  and provider.pull_id > 0 and (provider.repository_id, provider.pull_id)<>($2, $3)
	  and ((provider.merge_sha<>'' and provider.merge_sha=evidence.merge_sha)
	    or (provider.repo=evidence.repo and (evidence.merge_sha='' or provider.merge_sha='')))
)`

// FlowMergeObservation uses the earliest supported clock. A spelling with no recorded merge
// keeps its clock when no competing provider can account for that observation.
// The pre-record marker always denies credit, regardless of provider evidence.
func (s *Postgres) FlowMergeObservation(ctx context.Context, tx pgx.Tx, project string, pr PullRequest, beganAt time.Time, otherRepo string) (legacy, observedInRun bool, err error) {
	repositoryID, pullID := flowProviderIDs(pr)
	err = tx.QueryRow(ctx, `with matching as (
		select repo, number, first_recorded_at from flow_merge_identity_observations evidence
		where project=$1 and (
			($3::bigint > 0 and (repository_id, pull_id)=($2, $3))
			or (issue=$9 and number=$5 and merge_sha=lower($8) and $8::text <> ''
			    and ($3=0 or (pull_id=0 and not `+flowHasCompetingProvider+`)))
		)
	)
	select first_recorded_at = '-infinity', first_recorded_at >= $6
	from (
		select first_recorded_at from matching
		union all
		select o.first_recorded_at from flow_merge_observations o
		cross join lateral (
			select o.repo, o.number, coalesce(case when $8<>'' then o.merge_sha end, '') as merge_sha
		) evidence
		where o.project=$1
		  and ($3=0 or (o.repository_id, o.pull_id)=($2, $3)
		       or (o.pull_id is null and (o.first_recorded_at='-infinity' or not `+flowHasCompetingProvider+`)))
		  and (o.merge_sha is null or $8='' or o.merge_sha=lower($8))
		  and ((o.repo in (lower($4), lower($7)) and o.number=$5)
		          or (o.repo, o.number) in (select repo, number from matching))
	) observations order by first_recorded_at limit 1`,
		project, repositoryID, pullID, pr.Repo, pr.Number, beganAt, otherRepo, pr.MergeSHA, pr.Issue).Scan(&legacy, &observedInRun)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("read the first merge observation of %s#%d: %w", pr.Repo, pr.Number, err)
	}
	return legacy, observedInRun, nil
}

// FlowMergeHasOtherProvider checks whether a different provider pair can account for
// an unidentified observation. The current snapshot is recorded before this read.
func (s *Postgres) FlowMergeHasOtherProvider(ctx context.Context, tx pgx.Tx, project string, pr, observation PullRequest) (bool, error) {
	repositoryID, pullID := flowProviderIDs(pr)
	var other bool
	err := tx.QueryRow(ctx, `select `+flowHasCompetingProvider+`
		from (values (lower($4), $5::integer, lower($6))) as evidence(repo, number, merge_sha)`,
		project, repositoryID, pullID, observation.Repo, observation.Number, observation.MergeSHA).Scan(&other)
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
