package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Superseded before_merge evidence moves to cold storage after both issues have been done for
// seven days; newest-per-check/role and grandfathered CHECK exceptions remain hot.
// It is archived rather than expired because a merged head can be discovered after the pass.
// Inherited parent reads preserve old/current and past-cut evidence without a reader cutover.
// Maintenance invokes this bounded, restartable pass after its other sweeps.

const retentionPeriod = "7 days"
const retentionRunInterval = "24 hours"

const (
	retentionBatch            = 1000
	retentionFreshIssues      = 50
	retentionPassTimeout      = 45 * time.Second
	retentionStatementTimeout = 10 * time.Second
)

const (
	retentionPassLine          = "dispatch: check result archival pass"
	retentionFirstRunEndedLine = "dispatch: check result archival finished its first complete run"
)

// Historical rows that fail a grandfathered CHECK cannot be inserted into an inherited child.
// Public writes still satisfy those checks; keeping this fixed historical class hot changes no evidence.
const retentionCandidateClauses = `
       ci.status = 'done' and ci.closed_at <= now() - interval '` + retentionPeriod + `'
   and ri.status = 'done' and ri.closed_at <= now() - interval '` + retentionPeriod + `'
   and public.check_result_archivable(r)
   and exists (
     select 1 from public.events e
      where e.issue_key = r.check_issue_key and e.seq = r.event_seq and e.payload ->> 'when' = 'before_merge')
   and exists (
     select 1 from public.check_results n
      where n.check_artifact_id = r.check_artifact_id and n.check_block_id = r.check_block_id
        and n.role = r.role and (n.created_at, n.id) > (r.created_at, r.id))`

const retentionCandidates = `
select r.id::text, r.check_issue_key, r.issue_key
  from public.issues ci
  join public.artifacts a on a.issue_key = ci.key
  join only public.check_results r on r.check_artifact_id = a.id and r.check_issue_key = ci.key
  join public.issues ri on ri.key = r.issue_key
 where ci.key = any($1::text[]) and ` + retentionCandidateClauses + `
 order by ci.closed_at, ci.key, r.created_at, r.id
 limit $2`

const retentionFreshIssuesSQL = `
select key, closed_at from public.issues
 where status = 'done' and closed_at <= now() - interval '` + retentionPeriod + `'
   and (closed_at, key) > (coalesce($1::timestamptz, '-infinity'), coalesce($2::text, ''))
 order by closed_at, key
 limit $3`

const retentionRunEndsSQL = `
select c.run_ended_at is null
   and not exists (
         select 1 from public.issues i
          where i.status = 'done' and i.closed_at <= now() - interval '` + retentionPeriod + `'
            and (i.closed_at, i.key) > (coalesce(c.cursor_closed_at, '-infinity'), coalesce(c.cursor_issue_key, ''))),
       c.first_run_ended_at is null
  from public.check_results_archive c`

type retentionCandidate struct {
	id, checkIssue, recordingIssue string
}

type retentionIssue struct {
	key      string
	closedAt time.Time
}

type retentionBounds struct {
	batch, freshIssues int
	passTimeout        time.Duration
}

func (s *server) retentionBoundsNow() retentionBounds {
	return retentionBounds{
		batch:       cmp.Or(s.retentionTestBounds.batch, retentionBatch),
		freshIssues: cmp.Or(s.retentionTestBounds.freshIssues, retentionFreshIssues),
		passTimeout: cmp.Or(s.retentionTestBounds.passTimeout, retentionPassTimeout),
	}
}

type retentionCounts struct {
	issuesJudged, resultsArchived int
}

type retentionRunEnd struct {
	startedAt time.Time
	totals    retentionCounts
}

func (s *server) retainCheckResults(ctx context.Context, logger *slog.Logger) error {
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return nil
	}
	bounds := s.retentionBoundsNow()
	ctx, cancel := context.WithTimeout(ctx, bounds.passTimeout)
	defer cancel()
	pool := s.deps.Store.Pool
	cursor, err := startRetentionRun(ctx, pool)
	if err != nil {
		return err
	}
	fresh, err := freshRetentionIssues(ctx, pool, cursor, bounds.freshIssues)
	if err != nil {
		return err
	}
	judged := make([]string, len(fresh))
	for i, issue := range fresh {
		judged[i] = issue.key
	}
	candidates, err := readRetentionCandidates(ctx, pool, judged, bounds.batch)
	if err != nil {
		return err
	}
	if s.retentionBeforeJudge != nil {
		s.retentionBeforeJudge()
	}
	var counts retentionCounts
	end, err := s.judgeRetention(ctx, fresh, judged, candidates, bounds, &counts)
	if err != nil {
		return err
	}
	if counts.issuesJudged > 0 || counts.resultsArchived > 0 {
		logger.Info(retentionPassLine, "issues_judged", counts.issuesJudged, "results_archived", counts.resultsArchived)
	}
	if end != nil {
		logger.Info(retentionFirstRunEndedLine, "started_at", end.startedAt,
			"issues_judged", end.totals.issuesJudged, "results_archived", end.totals.resultsArchived)
	}
	return nil
}

func startRetentionRun(ctx context.Context, pool *store.Pool) (*retentionIssue, error) {
	if _, err := pool.Exec(ctx, `
		update public.check_results_archive
		   set run_started_at = now(), run_ended_at = null, cursor_closed_at = null, cursor_issue_key = null,
		       issues_judged = 0, results_archived = 0
		 where run_started_at is null
		    or (run_ended_at is not null and run_started_at <= now() - interval '`+retentionRunInterval+`')`); err != nil {
		return nil, fmt.Errorf("start a check result archive run: %w", err)
	}
	var closedAt *time.Time
	var issueKey *string
	if err := pool.QueryRow(ctx, `select cursor_closed_at, cursor_issue_key from public.check_results_archive`).Scan(&closedAt, &issueKey); err != nil {
		return nil, fmt.Errorf("read the check result archive cursor: %w", err)
	}
	if closedAt != nil && issueKey != nil {
		return &retentionIssue{key: *issueKey, closedAt: *closedAt}, nil
	}
	return nil, nil
}

func freshRetentionIssues(ctx context.Context, pool *store.Pool, cursor *retentionIssue, limit int) ([]retentionIssue, error) {
	var closedAt *time.Time
	var key *string
	if cursor != nil {
		closedAt, key = &cursor.closedAt, &cursor.key
	}
	rows, err := pool.Query(ctx, retentionFreshIssuesSQL, closedAt, key, limit)
	if err != nil {
		return nil, fmt.Errorf("read the done issues after the archive cursor: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (retentionIssue, error) {
		var issue retentionIssue
		err := row.Scan(&issue.key, &issue.closedAt)
		return issue, err
	})
}

func readRetentionCandidates(ctx context.Context, q store.Queryer, issues []string, limit int) ([]retentionCandidate, error) {
	rows, err := q.Query(ctx, retentionCandidates, issues, limit)
	if err != nil {
		return nil, fmt.Errorf("read the hot archive candidates: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (retentionCandidate, error) {
		var candidate retentionCandidate
		err := row.Scan(&candidate.id, &candidate.checkIssue, &candidate.recordingIssue)
		return candidate, err
	})
}

func (s *server) judgeRetention(
	ctx context.Context, fresh []retentionIssue, judged []string, read []retentionCandidate,
	bounds retentionBounds, counts *retentionCounts,
) (_ *retentionRunEnd, err error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		if rollbackErr := tx.Rollback(ctx); rollbackErr != nil && !errors.Is(rollbackErr, pgx.ErrTxClosed) {
			err = errors.Join(err, fmt.Errorf("roll back the archive pass: %w", rollbackErr))
		}
	}()
	if _, err := tx.Exec(ctx, fmt.Sprintf("set local statement_timeout = '%dms'", retentionStatementTimeout.Milliseconds())); err != nil {
		return nil, err
	}
	owners := make([]store.Owner, 0, len(judged)+len(read))
	locked := make(map[string]bool, len(judged)+len(read))
	for _, key := range judged {
		owners = append(owners, store.IssueOwner(key))
		locked[key] = true
	}
	for _, candidate := range read {
		if key := candidate.recordingIssue; !locked[key] {
			owners = append(owners, store.IssueOwner(key))
			locked[key] = true
		}
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return nil, fmt.Errorf("lock the archive candidates' owners: %w", err)
	}
	candidates, err := readRetentionCandidates(ctx, tx, judged, bounds.batch)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		if locked[candidate.recordingIssue] {
			ids = append(ids, candidate.id)
		}
	}
	if len(ids) > 0 {
		if err := tx.QueryRow(ctx, `select public.archive_check_results($1::uuid[])`, ids).Scan(&counts.resultsArchived); err != nil {
			return nil, fmt.Errorf("archive the selected hot results: %w", err)
		}
		if s.retentionDeletesMergedHeads {
			for _, id := range ids {
				if _, err := tx.Exec(ctx, `select set_config('dispatch.result_transfer', $1, true)`, id); err != nil {
					return nil, err
				}
				if _, err := tx.Exec(ctx, `delete from only public.check_results_cold r where r.id = $1::uuid
					and exists (select 1 from public.pull_request_heads h where h.head_sha = r.commit_sha and h.state = 'merged')`, id); err != nil {
					return nil, err
				}
			}
		}
	}
	for _, issue := range fresh {
		remaining, err := readRetentionCandidates(ctx, tx, []string{issue.key}, 1)
		if err != nil {
			return nil, err
		}
		if len(remaining) > 0 {
			break
		}
		if _, err := tx.Exec(ctx, `update public.check_results_archive set cursor_closed_at = $1, cursor_issue_key = $2`, issue.closedAt, issue.key); err != nil {
			return nil, fmt.Errorf("advance the archive cursor: %w", err)
		}
	}
	counts.issuesJudged = len(judged)
	if _, err := tx.Exec(ctx, `update public.check_results_archive
		set issues_judged = issues_judged + $1, results_archived = results_archived + $2`, counts.issuesJudged, counts.resultsArchived); err != nil {
		return nil, err
	}
	end, err := endRetentionRun(ctx, tx)
	if err != nil {
		return nil, err
	}
	if s.retentionBeforeCommit != nil {
		if err := s.retentionBeforeCommit(ctx, tx); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit the archive pass: %w", err)
	}
	return end, nil
}

func endRetentionRun(ctx context.Context, tx pgx.Tx) (*retentionRunEnd, error) {
	var ends, first bool
	if err := tx.QueryRow(ctx, retentionRunEndsSQL).Scan(&ends, &first); err != nil {
		return nil, err
	}
	if !ends {
		return nil, nil
	}
	var end retentionRunEnd
	if err := tx.QueryRow(ctx, `update public.check_results_archive
		set run_ended_at = now(), first_run_ended_at = coalesce(first_run_ended_at, now())
		returning run_started_at, issues_judged, results_archived`).Scan(&end.startedAt, &end.totals.issuesJudged, &end.totals.resultsArchived); err != nil {
		return nil, err
	}
	if !first {
		return nil, nil
	}
	return &end, nil
}
