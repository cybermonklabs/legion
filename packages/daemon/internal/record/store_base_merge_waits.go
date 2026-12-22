package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

func (s *Postgres) RememberBaseMergeWait(ctx context.Context, tx pgx.Tx, repo, partner string, number int, fromBase, toBase string) ([]BaseMergeClockRead, error) {
	// Consume the dependent's direct notices at its base change. A marker supplies a cutoff;
	// do not infer when a candidate was created from the order its events arrived.
	rows, err := tx.Query(ctx, `with expired as (
		delete from pull_request_base_merge_waits w using pull_requests prior
		where w.dependent_repo = $1 and w.dependent_number = $2
		  and (prior.repo, prior.number) = (w.base_repo, w.base_number)
		  and w.notified
		returning prior.branch, prior.base, prior.merged_at
	), cutoff as (
		select count(*) > 0 as told, case when count(*) = count(merged_at) then max(merged_at) end as merged_at
		from expired where branch = $3 and base = $5
	), candidates as materialized (
		select pr.repo, pr.number, pr.base = $5 as same_target, pr.created_at, cutoff.*,
		  count(*) filter (where pr.base = $5) over () as on_target
		from pull_requests pr cross join cutoff
		where lower(pr.repo) in (lower($1), lower(nullif($4, ''))) and pr.branch = $3
		  and pr.state <> 'merged' and pr.number <> $2
		  and (not told or cutoff.merged_at is null or pr.created_at is null or pr.created_at >= cutoff.merged_at)
	), saved as (
		insert into pull_request_base_merge_waits (base_repo, base_number, dependent_repo, dependent_number, prior_notice, notice_merged_at)
		select repo, number, $1, $2, told, merged_at from candidates
		where on_target <> 1 or same_target
		on conflict do nothing
		returning base_repo, base_number
	)
	select repo, number from candidates
	join saved on (repo, number) = (base_repo, base_number)
	where told and merged_at is not null and created_at is null`, repo, number, fromBase, partner, toBase)
	if err != nil {
		return nil, fmt.Errorf("remember the base merge wait of %s#%d: %w", repo, number, err)
	}
	defer rows.Close()
	var reads []BaseMergeClockRead
	for rows.Next() {
		var read BaseMergeClockRead
		if err := rows.Scan(&read.Repo, &read.Number); err != nil {
			return nil, fmt.Errorf("scan a base merge clock read: %w", err)
		}
		reads = append(reads, read)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("collect base merge clock reads: %w", err)
	}
	return reads, nil
}

// baseMergeWaitsSQL takes only a wait whose source matches the dependent's current base and
// stands alone. A same-target merge is not proof when another candidate is still possible. A
// different target, or a creation clock before a notice already sent, disqualifies just that pair.
const baseMergeWaitsSQL = `with waits as materialized (
	select w.base_repo, w.base_number, w.dependent_repo, w.dependent_number,
	  dependent.base = $5 as matches_target,
	  coalesce(w.prior_notice and source.created_at < w.notice_merged_at, false) as already_told,
	  (not w.prior_notice or coalesce(source.created_at > w.notice_merged_at, false))
	    and not exists (
	      select 1 from pull_request_base_merge_waits rival
	      join pull_requests candidate on (candidate.repo, candidate.number) = (rival.base_repo, rival.base_number)
	      where (rival.dependent_repo, rival.dependent_number) = (w.dependent_repo, w.dependent_number)
	        and (rival.base_repo, rival.base_number) <> (w.base_repo, w.base_number) and not rival.notified
	        and lower(candidate.repo) in (lower($1), lower(nullif($3, ''))) and candidate.branch = $2
	        and (not rival.prior_notice or candidate.created_at is null or rival.notice_merged_at is null
	          or candidate.created_at >= rival.notice_merged_at)
	    ) as resolved
	from pull_request_base_merge_waits w
	join pull_requests source on (source.repo, source.number) = (w.base_repo, w.base_number)
	join pull_requests dependent on (dependent.repo, dependent.number) = (w.dependent_repo, w.dependent_number)
	where w.base_repo = (select repo from pull_requests where lower(repo) = lower($1) and number = $4)
	  and w.base_number = $4 and not w.notified
), retired as (
	delete from pull_request_base_merge_waits w using waits, pull_requests source
	where (w.dependent_repo, w.dependent_number) = (waits.dependent_repo, waits.dependent_number)
	  and (source.repo, source.number) = (w.base_repo, w.base_number) and not w.notified
	  and ((w.base_repo, w.base_number) = (waits.base_repo, waits.base_number) and (not waits.matches_target or waits.already_told)
	    or waits.matches_target and waits.resolved and source.branch = $2
	      and lower(source.repo) in (lower($1), lower(nullif($3, ''))))
)
`

const retargetedBaseMergeDependentsSQL = `select ` + pullRequestColumns + ` from waits
	join pull_requests on repo = dependent_repo and number = dependent_number
	where waits.matches_target and waits.resolved and base <> $2 and state = 'open'`

func (s *Postgres) TakeBaseMergedDependents(ctx context.Context, tx pgx.Tx, merged PullRequest, partner string) ([]PullRequest, error) {
	return takeBaseMergeDependents(ctx, tx, merged, partner, baseMergeWaitsSQL+
		openPullRequestsOnBaseSQL+` union all `+retargetedBaseMergeDependentsSQL+` order by issue, branch, number`)
}

func (s *Postgres) TakeRetargetedBaseMergeWaits(ctx context.Context, tx pgx.Tx, merged PullRequest, partner string) ([]PullRequest, error) {
	return takeBaseMergeDependents(ctx, tx, merged, partner, baseMergeWaitsSQL+
		retargetedBaseMergeDependentsSQL+` order by issue, branch, number`)
}

func takeBaseMergeDependents(ctx context.Context, tx pgx.Tx, merged PullRequest, partner string, query string) ([]PullRequest, error) {
	if merged.Branch == "" {
		return nil, nil
	}
	rows, err := tx.Query(ctx, query, merged.Repo, merged.Branch, partner, merged.Number, merged.Base)
	describe := fmt.Sprintf("take the dependents of merged pull request %s#%d", merged.Repo, merged.Number)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return collectPullRequests(rows, describe, "TakeBaseMergedDependents")
}

func (s *Postgres) MarkBaseMergedNotified(ctx context.Context, tx pgx.Tx, merged, dependent *PullRequest, partner string) error {
	// A direct notice settles any older wait for this dependent on the same branch. Keep the
	// pair being marked out of the delete: the upsert gives it a marker in this statement.
	_, err := tx.Exec(ctx, `with retired as (
		delete from pull_request_base_merge_waits w using pull_requests candidate
		where w.dependent_repo = $3 and w.dependent_number = $4 and not w.notified
		  and (candidate.repo, candidate.number) = (w.base_repo, w.base_number)
		  and (w.base_repo, w.base_number) <> ($1, $2)
		  and lower(candidate.repo) in (lower($1), lower(nullif($5, ''))) and candidate.branch = $6
	)
	insert into pull_request_base_merge_waits (base_repo, base_number, dependent_repo, dependent_number, notified)
	values ($1, $2, $3, $4, true)
	on conflict (base_repo, base_number, dependent_repo, dependent_number)
	do update set notified = true, prior_notice = false, notice_merged_at = null`,
		merged.Repo, merged.Number, dependent.Repo, dependent.Number, partner, merged.Branch)
	if err != nil {
		return fmt.Errorf("remember the base merge notice for %s#%d: %w", dependent.Repo, dependent.Number, err)
	}
	return nil
}

const fillPullRequestCreationClockSQL = `update pull_requests set created_at = $3
	where lower(repo) = lower($1) and number = $2 and created_at is null`

func (s *Postgres) RecordBaseMergeClock(ctx context.Context, tx pgx.Tx, repo, partner string, number int, createdAt time.Time) ([]PullRequest, error) {
	// A read can complete after the merge or disqualify one candidate for an already merged
	// sibling. Recheck only this branch's merged sources with waits, not direct dependents.
	rows, err := tx.Query(ctx, `with filled as (`+fillPullRequestCreationClockSQL+`)
	select `+pullRequestColumns+` from pull_requests
	where lower(repo) in (lower($1), lower(nullif($4, '')))
	  and branch = (select branch from pull_requests where lower(repo) = lower($1) and number = $2)
	  and state = 'merged' and exists (select 1 from pull_request_base_merge_waits w
	    where (w.base_repo, w.base_number) = (pull_requests.repo, pull_requests.number) and not w.notified)
	order by merged_at, number`, repo, number, createdAt, partner)
	describe := fmt.Sprintf("record the creation clock of %s#%d", repo, number)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return collectPullRequests(rows, describe, "RecordBaseMergeClock")
}
