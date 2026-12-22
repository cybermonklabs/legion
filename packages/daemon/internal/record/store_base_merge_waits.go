package record

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func (s *Postgres) RememberBaseMergeWait(ctx context.Context, tx pgx.Tx, repo, partner string, number int, fromBase, toBase string, at time.Time, fact string) ([]BaseMergeClockRead, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	// A candidate can retarget before any dependent has a wait. Keep that observation on
	// the candidate, so a match created by its own retarget is not preferred over a rival.
	rows, err := tx.Query(ctx, `with observed as (
		update pull_requests set base_merge_retargeted_at = $6, base_merge_retarget_fact = $7
		where repo = $1 and number = $2
	), expired as (
		delete from pull_request_base_merge_waits
		where dependent_repo = $1 and dependent_number = $2 and notified
		returning base_branch, base_merged_at
	), cutoff as (
		select count(*) > 0 as told, case when count(*) = count(base_merged_at) then max(base_merged_at) end as merged_at
		from expired where base_branch = $3
	), candidates as materialized (
		select lower(pr.repo) as repo, pr.number, pr.base = $5 as same_target, pr.created_at, cutoff.*,
		  count(*) filter (where pr.base = $5) over () as on_target,
		  pr.base_merge_retargeted_at is null as stayed_on_target
		from pull_requests pr cross join cutoff
		where lower(pr.repo) in (lower($1), lower(nullif($4, ''))) and pr.branch = $3
		  and pr.state <> 'merged' and pr.number <> $2
		  and (not told or cutoff.merged_at is null or pr.created_at is null or pr.created_at >= cutoff.merged_at)
	), saved as (
		insert into pull_request_base_merge_waits (base_repo, base_number, base_branch, dependent_repo, dependent_number,
		  prior_notice, notice_merged_at, base_created_at)
		select repo, number, $3, $1, $2, told, merged_at, created_at from candidates
		where not exists (select 1 from candidates where on_target = 1 and same_target and stayed_on_target)
		   or same_target
		on conflict do nothing
		returning base_repo, base_number
	)
	select repo, number from candidates
	join saved on (repo, number) = (base_repo, base_number)
	where told and merged_at is not null and created_at is null`, repo, number, fromBase, partner, toBase, at, fact)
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

// TakeBaseMergedDependents stamps the recorded merge on its saved waits and finds the
// open pull requests still on the branch. Only merges with saved waits need reconciliation.
func (s *Postgres) TakeBaseMergedDependents(ctx context.Context, tx pgx.Tx, merge PullRequest, partner string) ([]PullRequest, bool, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, false, err
	}
	rows, err := tx.Query(ctx, `with ended as (
		delete from pull_request_base_merge_waits where dependent_repo = $1 and dependent_number = $4
	), pending as (
		update pull_request_base_merge_waits
		set base_issue = $5, base_target = $6, base_merge_sha = $7, base_merged_at = $8
		where base_repo in (lower($1), lower(nullif($3, ''))) and base_number = $4 and not notified
		  and (dependent_repo, dependent_number) <> ($1, $4)
		returning 1
	)
	select false, issue, repo, number, branch, base, `+pullRequestLinked+openPullRequestsOnBaseFilter+` and $2 <> ''
	union all select true, '', '', 0, '', '', false where exists (select 1 from pending)
	order by 2, 5, 4`, merge.Repo, merge.Branch, partner, merge.Number, merge.Issue, merge.Base, merge.MergeSHA, knownBaseMergeTime(merge.MergedAt))
	if err != nil {
		return nil, false, fmt.Errorf("find the dependents of merged pull request %s#%d: %w", merge.Repo, merge.Number, err)
	}
	defer rows.Close()
	var out []PullRequest
	pending := false
	for rows.Next() {
		var deferred bool
		var pr PullRequest
		if err := rows.Scan(&deferred, &pr.Issue, &pr.Repo, &pr.Number, &pr.Branch, &pr.Base, &pr.Linked); err != nil {
			return nil, false, fmt.Errorf("scan a base merge recipient: %w", err)
		}
		if deferred {
			pending = true
		} else {
			out = append(out, pr)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("collect base merge recipients: %w", err)
	}
	return out, pending, nil
}

func knownBaseMergeTime(at time.Time) *time.Time {
	if at.IsZero() {
		return nil
	}
	return &at
}

func (s *Postgres) MarkBaseMergedNotified(ctx context.Context, tx pgx.Tx, merged, dependent *PullRequest) error {
	// Keep the direct notice's old branch and merge time even if the prerequisite's own row
	// is cleared before the dependent moves off the branch.
	_, err := tx.Exec(ctx, `with retired as (
		delete from pull_request_base_merge_waits
		where dependent_repo = $3 and dependent_number = $4 and not notified and base_branch = $5
		  and (base_repo, base_number) <> (lower($1), $2)
	)
	insert into pull_request_base_merge_waits
		(base_repo, base_number, dependent_repo, dependent_number, base_branch, base_merged_at, notified)
	values (lower($1), $2, $3, $4, $5, $6, true)
	on conflict (base_repo, base_number, dependent_repo, dependent_number)
	do update set notified = true, prior_notice = false, notice_merged_at = null, base_merged_at = excluded.base_merged_at`,
		merged.Repo, merged.Number, dependent.Repo, dependent.Number, merged.Branch, knownBaseMergeTime(merged.MergedAt))
	if err != nil {
		return fmt.Errorf("remember the base merge notice for %s#%d: %w", dependent.Repo, dependent.Number, err)
	}
	return nil
}

const fillPullRequestCreationClockSQL = `update pull_requests set created_at = $3
	where lower(repo) = lower($1) and number = $2 and created_at is null`

func (s *Postgres) RecordBaseMergeClock(ctx context.Context, tx pgx.Tx, repo, partner string, number int, createdAt time.Time) error {
	if err := treelock.ProjectRead(ctx); err != nil {
		return err
	}
	// The ordinary row can be gone. The saved merge still needs the clock, and a
	// repeated read cannot replace a creation time already recorded.
	_, err := tx.Exec(ctx, `with filled as (`+fillPullRequestCreationClockSQL+`)
	update pull_request_base_merge_waits w
	set base_created_at = coalesce((
		select pr.created_at from pull_requests pr
		where lower(pr.repo) in (lower($1), lower(nullif($4, ''))) and pr.number = $2 and pr.created_at is not null
		order by (lower(pr.repo) = lower($1)) desc limit 1
	), $3)
	where w.base_repo in (lower($1), lower(nullif($4, ''))) and w.base_number = $2
	  and not w.notified and w.base_created_at is null`, repo, number, createdAt, partner)
	if err != nil {
		return fmt.Errorf("record the creation clock of %s#%d: %w", repo, number, err)
	}
	return nil
}

// BaseMergeSignal identifies the pull request that changed the evidence. A close event can
// request a read, but only VerifiedClosedAt (the GitHub answer's clock) is proof of closure.
type BaseMergeSignal struct {
	Repo, Partner    string
	Number           int
	ReadClosed       bool
	VerifiedClosedAt time.Time
}

type RetargetedBaseNotice struct {
	Merge, Dependent PullRequest
}

type BaseMergeReadRequest struct {
	Issue string
	Read  BaseMergeClockRead
}

type BaseMergeResolution struct {
	Notices []RetargetedBaseNotice
	Reads   []BaseMergeReadRequest
}

type baseMergePair struct {
	source, dependent PullRequest
	priorNotice       bool
	noticeAt          *time.Time
}

const affectedBaseMergePairs = `with affected as materialized (
	select dependent_repo, dependent_number, base_branch from pull_request_base_merge_waits
	where base_repo in (lower($1), lower(nullif($2, ''))) and base_number = $3 and not notified
	union
	select w.dependent_repo, w.dependent_number, w.base_branch from pull_requests dep
	join pull_request_base_merge_waits w on (w.dependent_repo, w.dependent_number) = (dep.repo, dep.number)
	where lower(dep.repo) in (lower($1), lower(nullif($2, ''))) and dep.number = $3 and not w.notified
)
select w.base_repo, w.base_number, w.base_branch, w.base_issue, w.base_target, w.base_merge_sha, w.base_merged_at,
  coalesce(w.base_created_at, live.created_at), coalesce(live.state, ''), live.head_updated_at, w.prior_notice, w.notice_merged_at,
  pull_requests.issue, pull_requests.repo, pull_requests.number, pull_requests.branch, pull_requests.base,
  pull_requests.state, pull_requests.head_updated_at, ` + pullRequestLinked + `
from affected a
join pull_request_base_merge_waits w on (w.dependent_repo, w.dependent_number, w.base_branch) =
  (a.dependent_repo, a.dependent_number, a.base_branch)
join pull_requests on (pull_requests.repo, pull_requests.number) = (w.dependent_repo, w.dependent_number)
left join lateral (
  select state, head_updated_at, created_at from pull_requests p
  where lower(p.repo) in (lower($1), lower(nullif($2, ''))) and p.number = w.base_number
  order by (lower(p.repo) = w.base_repo) desc limit 1
) live on true
where not w.notified
order by w.dependent_repo, w.dependent_number, w.base_branch, w.base_repo, w.base_number`

// ReconcileBaseMergeWaits revisits only the waits that name the changed pull request. It
// does not replay the direct lookup, including when a clock read finishes after the merge.
func (s *Postgres) ReconcileBaseMergeWaits(ctx context.Context, tx pgx.Tx, signal BaseMergeSignal) (BaseMergeResolution, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return BaseMergeResolution{}, err
	}
	rows, err := tx.Query(ctx, affectedBaseMergePairs, signal.Repo, signal.Partner, signal.Number)
	if err != nil {
		return BaseMergeResolution{}, fmt.Errorf("read affected base merge waits of %s#%d: %w", signal.Repo, signal.Number, err)
	}
	defer rows.Close()
	var result BaseMergeResolution
	var group []baseMergePair
	var retired baseMergePairKeys
	for rows.Next() {
		var pair baseMergePair
		s, d := &pair.source, &pair.dependent
		var mergedAt, createdAt, headAt *time.Time
		if err := rows.Scan(&s.Repo, &s.Number, &s.Branch, &s.Issue, &s.Base, &s.MergeSHA, &mergedAt,
			&createdAt, &s.State, &headAt, &pair.priorNotice, &pair.noticeAt, &d.Issue, &d.Repo, &d.Number, &d.Branch, &d.Base,
			&d.State, &d.HeadUpdatedAt, &d.Linked); err != nil {
			return BaseMergeResolution{}, fmt.Errorf("scan affected base merge wait: %w", err)
		}
		s.MergedAt, s.CreatedAt, s.HeadUpdatedAt = utcOrZero(mergedAt), utcOrZero(createdAt), utcOrZero(headAt)
		if len(group) != 0 && (group[0].dependent.Repo != d.Repo || group[0].dependent.Number != d.Number || group[0].source.Branch != s.Branch) {
			resolveBaseMergeGroup(group, signal, &result, &retired)
			group = group[:0]
		}
		group = append(group, pair)
	}
	if err := rows.Err(); err != nil {
		return BaseMergeResolution{}, fmt.Errorf("collect affected base merge waits: %w", err)
	}
	resolveBaseMergeGroup(group, signal, &result, &retired)
	if len(retired.sourceNumber) != 0 {
		if err := retired.delete(ctx, tx, &result); err != nil {
			return BaseMergeResolution{}, err
		}
	}
	return result, nil
}

// A concurrent fact can settle the same pair. Only the transaction that actually deleted
// the pair queues its notice.
func (k baseMergePairKeys) delete(ctx context.Context, tx pgx.Tx, result *BaseMergeResolution) error {
	rows, err := tx.Query(ctx, `delete from pull_request_base_merge_waits
		using unnest($1::text[], $2::int[], $3::text[], $4::int[]) as retired(repo, number, dep_repo, dep_number)
		where (base_repo, base_number, dependent_repo, dependent_number) =
		  (retired.repo, retired.number, retired.dep_repo, retired.dep_number) and not notified
		returning base_repo, base_number, dependent_repo, dependent_number`,
		k.sourceRepo, k.sourceNumber, k.dependentRepo, k.dependentNumber)
	if err != nil {
		return fmt.Errorf("retire settled base merge waits: %w", err)
	}
	defer rows.Close()
	type key struct {
		source, dep             string
		sourceNumber, depNumber int
	}
	var won map[key]bool
	if len(result.Notices) != 0 {
		won = make(map[key]bool, len(result.Notices))
	}
	for rows.Next() {
		var pair key
		if err := rows.Scan(&pair.source, &pair.sourceNumber, &pair.dep, &pair.depNumber); err != nil {
			return fmt.Errorf("read a retired base merge wait: %w", err)
		}
		if won != nil {
			won[pair] = true
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("collect retired base merge waits: %w", err)
	}
	keep := result.Notices[:0]
	for _, n := range result.Notices {
		if won[key{n.Merge.Repo, n.Dependent.Repo, n.Merge.Number, n.Dependent.Number}] {
			keep = append(keep, n)
		}
	}
	result.Notices = keep
	return nil
}

func (s BaseMergeSignal) names(pr PullRequest) bool {
	return pr.Number == s.Number && (strings.EqualFold(pr.Repo, s.Repo) || strings.EqualFold(pr.Repo, s.Partner))
}

func (s BaseMergeSignal) confirmsClosed(pr PullRequest) bool {
	return pr.State == PullRequestClosed && !s.VerifiedClosedAt.IsZero() && !s.VerifiedClosedAt.Before(pr.HeadUpdatedAt) && s.names(pr)
}

type baseMergePairKeys struct {
	sourceRepo, dependentRepo     []string
	sourceNumber, dependentNumber []int32
}

func (k *baseMergePairKeys) add(w baseMergePair) {
	k.sourceRepo = append(k.sourceRepo, w.source.Repo)
	k.sourceNumber = append(k.sourceNumber, int32(w.source.Number))
	k.dependentRepo = append(k.dependentRepo, w.dependent.Repo)
	k.dependentNumber = append(k.dependentNumber, int32(w.dependent.Number))
}

func (w baseMergePair) clockAllowsNotice() bool {
	return !w.priorNotice || (w.noticeAt != nil && w.source.CreatedAt.After(*w.noticeAt))
}

func (w baseMergePair) alreadyTold() bool {
	return w.priorNotice && w.noticeAt != nil && !w.source.CreatedAt.IsZero() && w.source.CreatedAt.Before(*w.noticeAt)
}

func resolveBaseMergeGroup(group []baseMergePair, signal BaseMergeSignal, result *BaseMergeResolution, retired *baseMergePairKeys) {
	if len(group) == 0 {
		return
	}
	dependent := group[0].dependent
	if dependent.State == PullRequestMerged || signal.confirmsClosed(dependent) {
		for _, pair := range group {
			retired.add(pair)
		}
		return
	}
	// A confirmed rival can only settle a group in which a matching competing merge was
	// recorded. In particular, do not drop a closed pull request merely on its webhook.
	hasMatchingMerge := false
	for _, pair := range group {
		if pair.source.MergeSHA != "" && pair.source.Base == dependent.Base && !pair.alreadyTold() {
			hasMatchingMerge = true
			break
		}
	}
	eligible := group[:0]
	undecided := false
	for _, pair := range group {
		if pair.alreadyTold() || (pair.source.MergeSHA != "" && pair.source.Base != dependent.Base) ||
			(hasMatchingMerge && pair.source.MergeSHA == "" && signal.confirmsClosed(pair.source)) {
			retired.add(pair)
			continue
		}
		eligible = append(eligible, pair)
		undecided = undecided || pair.source.MergeSHA == "" || !pair.clockAllowsNotice()
	}
	switch {
	case len(eligible) == 1 && !undecided && dependent.State == PullRequestOpen && dependent.Base != eligible[0].source.Branch:
		pair := eligible[0]
		result.Notices = append(result.Notices, RetargetedBaseNotice{Merge: pair.source, Dependent: dependent})
		retired.add(pair)
	case len(eligible) > 1 && !undecided:
		// Every possible source merged into this target, and no read can break the tie.
		for _, pair := range eligible {
			retired.add(pair)
		}
	case signal.ReadClosed && len(eligible) != 0:
		if dependent.State == PullRequestClosed && signal.names(dependent) {
			result.readClose(dependent.Issue, dependent)
		}
		if hasMatchingMerge {
			for _, pair := range eligible {
				if pair.source.MergeSHA == "" && pair.source.State == PullRequestClosed {
					result.readClose(dependent.Issue, pair.source)
				}
			}
		}
	}
}

func (r *BaseMergeResolution) readClose(issue string, pr PullRequest) {
	for _, existing := range r.Reads {
		if existing.Read.Number == pr.Number && strings.EqualFold(existing.Read.Repo, pr.Repo) {
			return
		}
	}
	r.Reads = append(r.Reads, BaseMergeReadRequest{Issue: issue,
		Read: BaseMergeClockRead{Repo: pr.Repo, Number: pr.Number, CheckClosed: true}})
}
