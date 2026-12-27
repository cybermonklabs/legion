package record

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type RenameTable string

const (
	RenameTableIssues               RenameTable = "issues"
	RenameTablePullRequests         RenameTable = "pull_requests"
	RenameTableClearedPullRequests  RenameTable = "cleared_pull_requests"
	RenameTableProductionChecks     RenameTable = "production_checks"
	RenameTableRepoNotes            RenameTable = "repo_notes"
	RenameTableMergeSnapshot        RenameTable = "merge_snapshot"
	RenameTablePullRequestLinks     RenameTable = "pull_request_links"
	RenameTableOutbox               RenameTable = "outbox"
	RenameTableReviewAssignments    RenameTable = "review_assignments"
	RenameTableOverdueCheckReceipts RenameTable = "post_merge_overdue_check_receipts"
	RenameTableFlowRuns             RenameTable = "flow_runs"
	RenameTableFlowObservations     RenameTable = "flow_merge_observations"
	RenameTableFlowLegacyRepos      RenameTable = "flow_legacy_repos"
)

var RenameTables = []RenameTable{RenameTableIssues, RenameTablePullRequests, RenameTableClearedPullRequests, RenameTableProductionChecks,
	RenameTableRepoNotes, RenameTableMergeSnapshot, RenameTablePullRequestLinks, RenameTableOutbox, RenameTableReviewAssignments, RenameTableOverdueCheckReceipts,
	RenameTableFlowRuns, RenameTableFlowObservations, RenameTableFlowLegacyRepos}

var renamedPayloadKinds = builtSQL("'" + strings.Join([]string{string(OutboxKindMergeQueueRead), string(OutboxKindMergeQueueRemoval),
	string(OutboxKindConflictConfirm),
	string(OutboxKindPullRequestLinkRead), string(OutboxKindPullRequestBranchRead)}, "', '") + "'")

type RenameCandidate struct {
	Issue     string
	Rows      map[RenameTable]int
	Spellings []string
	// Merges holds recorded source merges; the writer checks their repository IDs.
	Merges []Merge
}

func RenameCandidates(ctx context.Context, tx pgx.Tx, project, from string, keys []string) ([]RenameCandidate, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	byIssue := map[string]*RenameCandidate{}
	for _, read := range []struct {
		table RenameTable
		sql   string
	}{
		{RenameTableIssues, `select key, repo, github_repo from issues
			where project = $1 and (lower(repo) = lower($2) or lower(github_repo) = lower($2))
			and ($3::text[] is null or key = any($3))`},
		{RenameTablePullRequests, `select p.issue, p.repo, ''::text from pull_requests p join issues i on i.key = p.issue
			where i.project = $1 and lower(p.repo) = lower($2) and ($3::text[] is null or p.issue = any($3))`},
		{RenameTableClearedPullRequests, `select c.issue, c.repo, ''::text from cleared_pull_requests c join issues i on i.key = c.issue
			where i.project = $1 and lower(c.repo) = lower($2) and ($3::text[] is null or c.issue = any($3))`},
		{RenameTableProductionChecks, `select c.issue, c.repo, ''::text from production_checks c join issues i on i.key = c.issue
			where i.project = $1 and lower(c.repo) = lower($2) and ($3::text[] is null or c.issue = any($3))`},
		{RenameTableRepoNotes, `select n.issue, n.resolved_repo, ''::text from repo_notes n
			where lower(n.resolved_repo) = lower($2) and ($3::text[] is null or n.issue = any($3))
			and (starts_with(n.issue, $1 || '-') or n.issue in (select key from issues where project = $1))`},
		{RenameTableMergeSnapshot, `select key, ''::text, ''::text from issues
			where project = $1 and (lower(merge_repo) = lower($2) or lower(next_change_follows_repo) = lower($2))
			and ($3::text[] is null or key = any($3))`},
		{RenameTablePullRequestLinks, `select l.issue, l.repo, ''::text from pull_request_links l join issues i on i.key = l.issue
			where i.project = $1 and lower(l.repo) = lower($2) and ($3::text[] is null or l.issue = any($3))`},
		{RenameTableOutbox, `select o.issue, o.payload->>'repo', ''::text from outbox o join issues i on i.key = o.issue
			where i.project = $1 and o.kind in (` + string(renamedPayloadKinds) + `) and lower(o.payload->>'repo') = lower($2)
			and ($3::text[] is null or o.issue = any($3))`},
		{RenameTableOverdueCheckReceipts, `select i.key, ''::text, ''::text from processed_events e
			join issues i on i.key = split_part(e.event_id, ':', 1)
			where e.source = '` + postMergeCheckOverdueReceiptSource + `' || upper($1) and i.project = $1
			and starts_with(split_part(e.event_id, ':', 2), lower($2) || '#')
			and ($3::text[] is null or i.key = any($3))`},
		{RenameTableReviewAssignments, `select a.issue, a.repo, ''::text from review_assignments a join issues i on i.key = a.issue
			where i.project = $1 and lower(a.repo) = lower($2) and ($3::text[] is null or a.issue = any($3))`},
		{RenameTableFlowRuns, `select issue, ''::text, ''::text from flow_runs where project=$1
			and (lower(delivery_repo)=lower($2) or lower(delivery_pr_repo)=lower($2))
			and ($3::text[] is null or issue=any($3))`},
		{RenameTableFlowObservations, `select '', '', '' from flow_merge_observations
			where project=$1 and repo=lower($2) and $3::text[] is null`},
		{RenameTableFlowLegacyRepos, `select '', '', '' from flow_legacy_repos
			where project=$1 and lower(repo)=lower($2) and $3::text[] is null`},
	} {
		rows, err := tx.Query(ctx, read.sql, project, from, keys)
		if err != nil {
			return nil, fmt.Errorf("read the %s rows of %s that name %s: %w", read.table, project, from, err)
		}
		for rows.Next() {
			var issue string
			var names [2]string
			if err := rows.Scan(&issue, &names[0], &names[1]); err != nil {
				rows.Close()
				return nil, fmt.Errorf("read the %s rows of %s that name %s: %w", read.table, project, from, err)
			}
			candidate := byIssue[issue]
			if candidate == nil {
				candidate = &RenameCandidate{Issue: issue, Rows: map[RenameTable]int{}}
				byIssue[issue] = candidate
			}
			candidate.Rows[read.table]++
			for _, name := range names {
				if strings.EqualFold(name, from) && !slices.Contains(candidate.Spellings, name) {
					candidate.Spellings = append(candidate.Spellings, name)
				}
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("read the %s rows of %s that name %s: %w", read.table, project, from, err)
		}
	}
	var snapshotKeys, pullKeys []string
	for key, candidate := range byIssue {
		if candidate.Rows[RenameTableMergeSnapshot] != 0 {
			snapshotKeys = append(snapshotKeys, key)
		}
		if candidate.Rows[RenameTablePullRequests] != 0 {
			pullKeys = append(pullKeys, key)
		}
	}
	// A source read failure stops the pair. Moving an unreadable merge to the new
	// name would hide it from a retry that still needs to record transfer evidence.
	records := NewStore()
	issues, err := records.IssuesOf(ctx, tx, project, snapshotKeys)
	if err != nil {
		return nil, err
	}
	for i := range issues {
		if merge := issues[i].Merge; merge.Merged() && merge.SHA != "" && strings.EqualFold(merge.Repo, from) {
			candidate := byIssue[issues[i].Key]
			candidate.Merges = append(candidate.Merges, merge)
		}
	}
	pulls, err := records.PullRequestSetsOf(ctx, tx, pullKeys)
	if err != nil {
		return nil, err
	}
	for key, set := range pulls {
		candidate := byIssue[key]
		for i := range set {
			pull := &set[i]
			if IssueMerged(pull) && pull.MergeSHA != "" && strings.EqualFold(pull.Repo, from) {
				candidate.Merges = append(candidate.Merges, pull.MergeSnapshot())
			}
		}
	}

	candidates := make([]RenameCandidate, 0, len(byIssue))
	for _, candidate := range byIssue {
		slices.Sort(candidate.Spellings)
		candidates = append(candidates, *candidate)
	}
	slices.SortFunc(candidates, func(a, b RenameCandidate) int { return cmp.Compare(a.Issue, b.Issue) })
	return candidates, nil
}

type RenameWrite struct {
	Rows    map[RenameTable]int
	Deleted []RenameCollision
}

type RenameCollision struct {
	Issue  string
	Holder string
	Repo   string
	To     string
	Branch string
	Number int
}

// CloseCheckMergeRename names a merge recorded under either name of a verified transfer.
type CloseCheckMergeRename struct {
	OldRepo, NewRepo string
	Number           int
	SHA              string
	RepositoryID     int64
}

func (s *Postgres) CloseCheckMergeRenames(ctx context.Context, tx pgx.Tx, issue string) ([]CloseCheckMergeRename, error) {
	rows, err := tx.Query(ctx, `select old_repo, new_repo, number, merge_sha, repository_id from close_check_merge_renames where issue=$1`, issue)
	if err != nil {
		return nil, fmt.Errorf("read verified repository transfers of %s: %w", issue, err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[CloseCheckMergeRename])
}

// RememberCloseCheckMergeRenames records a verified transfer only for merges already
// observed in that GitHub repository. Passing a spelling alone proves no merge.
func RememberCloseCheckMergeRenames(ctx context.Context, tx pgx.Tx, issue, from, to string, repositoryID int64, merges ...Merge) (bool, error) {
	if repositoryID <= 0 {
		return false, nil
	}
	var written bool
	for _, merge := range merges {
		if !strings.EqualFold(merge.Repo, from) || !merge.Merged() || merge.SHA == "" || merge.RepositoryID != repositoryID {
			continue
		}
		tag, err := tx.Exec(ctx, `insert into close_check_merge_renames (issue, old_repo, new_repo, number, merge_sha, repository_id)
			values ($1, lower($2), lower($3), $4, lower($5), $6)
			on conflict (issue, old_repo, new_repo, number, merge_sha, repository_id) do nothing`,
			issue, from, to, merge.Number, merge.SHA, repositoryID)
		if err != nil {
			return false, fmt.Errorf("record the verified repository transfer of %s from %s to %s: %w", issue, from, to, err)
		}
		written = written || tag.RowsAffected() != 0
	}
	return written, nil
}

func RenameIssueRepository(ctx context.Context, tx pgx.Tx, issue, from, to string) (RenameWrite, error) {
	written := RenameWrite{Rows: map[RenameTable]int{}}
	tag, err := tx.Exec(ctx, `update issues set
		repo = case when lower(repo) = lower($2) then $3 else repo end,
		github_repo = case when lower(github_repo) = lower($2) then $3 else github_repo end
		where key = $1 and (lower(repo) = lower($2) or lower(github_repo) = lower($2))`, issue, from, to)
	if err != nil {
		return RenameWrite{}, fmt.Errorf("write %s over %s on the record of %s: %w", to, from, issue, err)
	}
	written.Rows[RenameTableIssues] = int(tag.RowsAffected())

	rows, err := tx.Query(ctx, `select distinct on (mine.number) other.issue, other.repo, mine.repo, mine.branch, mine.number
		from pull_requests mine join pull_requests other
		on other.number = mine.number and lower(other.repo) = lower($3)
		where mine.issue = $1 and lower(mine.repo) = lower($2)
		order by mine.number, other.issue`, issue, from, to)
	if err != nil {
		return RenameWrite{}, fmt.Errorf("read whether a pull request of %s would hold %s twice: %w", issue, to, err)
	}
	collisions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (RenameCollision, error) {
		collision := RenameCollision{Issue: issue}
		err := row.Scan(&collision.Holder, &collision.To, &collision.Repo, &collision.Branch, &collision.Number)
		return collision, err
	})
	if err != nil {
		return RenameWrite{}, fmt.Errorf("read whether a pull request of %s would hold %s twice: %w", issue, to, err)
	}
	if len(collisions) > 0 {
		records := NewStore()
		for _, collision := range collisions {
			describe := fmt.Sprintf("delete pull request #%d of %s, which %s holds on %s", collision.Number, issue, collision.Holder, to)
			if err := records.clearPullRequests(ctx, tx, "issue = $1 and lower(repo) = lower($2) and number = $3", describe, "", 0,
				issue, from, collision.Number); err != nil {
				return RenameWrite{}, err
			}
		}
		written.Deleted = collisions
	}
	if _, err := tx.Exec(ctx, `delete from pull_request_links mine using pull_request_links other
		where mine.issue = $1 and lower(mine.repo) = lower($2) and lower(other.repo) = lower($3) and other.number = mine.number`,
		issue, from, to); err != nil {
		return RenameWrite{}, fmt.Errorf("delete the links of %s that %s holds twice: %w", issue, to, err)
	}
	tag, err = tx.Exec(ctx, "update pull_requests set repo = $3 where issue = $1 and lower(repo) = lower($2)", issue, from, to)
	if err != nil {
		return RenameWrite{}, fmt.Errorf("write %s over %s on the pull requests of %s: %w", to, from, issue, err)
	}
	written.Rows[RenameTablePullRequests] = int(tag.RowsAffected())
	if _, err := tx.Exec(ctx, `update step_starts s set pr_repo = $3 where s.issue = $1 and lower(s.pr_repo) = lower($2)
		and exists (select 1 from pull_requests p where p.issue = $1 and p.repo = $3 and p.number = s.pr_number)`, issue, from, to); err != nil {
		return RenameWrite{}, fmt.Errorf("write %s over %s on the pull requests the runs of %s name: %w", to, from, issue, err)
	}
	if _, err := tx.Exec(ctx, `update step_starts s set given_pull_repo = $3 where s.issue = $1 and s.given_pull_known and lower(s.given_pull_repo) = lower($2)
		and exists (select 1 from pull_requests p where p.issue = $1 and p.repo = $3 and p.number = s.given_pull_number)`, issue, from, to); err != nil {
		return RenameWrite{}, fmt.Errorf("write %s over %s on the saved pull requests of the runs of %s: %w", to, from, issue, err)
	}
	var cleared int
	if err := tx.QueryRow(ctx, `with moved as (
			delete from cleared_pull_requests where issue = $1 and lower(repo) = lower($2)
			returning number, head_updated_at, cleared_at),
		merged as (
			insert into cleared_pull_requests (repo, number, issue, head_updated_at, cleared_at)
			select $3, number, $1, max(head_updated_at), max(cleared_at) from moved group by number
			on conflict (repo, number) do update set issue = excluded.issue,
				head_updated_at = greatest(cleared_pull_requests.head_updated_at, excluded.head_updated_at),
				cleared_at = greatest(cleared_pull_requests.cleared_at, excluded.cleared_at))
		select count(*) from moved`, issue, from, to).Scan(&cleared); err != nil {
		return RenameWrite{}, fmt.Errorf("write %s over %s on the cleared pull requests of %s: %w", to, from, issue, err)
	}
	written.Rows[RenameTableClearedPullRequests] = cleared

	for _, write := range []struct {
		table RenameTable
		sql   string
	}{
		{RenameTableProductionChecks, "update production_checks set repo = $3 where issue = $1 and lower(repo) = lower($2)"},
		{RenameTableRepoNotes, "update repo_notes set resolved_repo = $3 where issue = $1 and lower(resolved_repo) = lower($2)"},
		{RenameTableMergeSnapshot, `update issues set
			merge_repo = case when lower(merge_repo) = lower($2) then $3 else merge_repo end,
			next_change_follows_repo = case when lower(next_change_follows_repo) = lower($2) then $3 else next_change_follows_repo end
			where key = $1 and (lower(merge_repo) = lower($2) or lower(next_change_follows_repo) = lower($2))`},
		{RenameTablePullRequestLinks, "update pull_request_links set repo = $3 where issue = $1 and lower(repo) = lower($2)"},
		{RenameTableOutbox, `update outbox set payload = jsonb_set(payload, '{repo}', to_jsonb($3::text))
			where issue = $1 and kind in (` + string(renamedPayloadKinds) + `) and lower(payload->>'repo') = lower($2)`},
		{RenameTableReviewAssignments, "update review_assignments set repo = $3 where issue = $1 and lower(repo) = lower($2)"},
		{RenameTableFlowRuns, `update flow_runs set
			delivery_repo=case when lower(delivery_repo)=lower($2) then $3 else delivery_repo end,
			delivery_pr_repo=case when lower(delivery_pr_repo)=lower($2) then $3 else delivery_pr_repo end
			where issue=$1 and (lower(delivery_repo)=lower($2) or lower(delivery_pr_repo)=lower($2))`},
	} {
		tag, err := tx.Exec(ctx, write.sql, issue, from, to)
		if err != nil {
			return RenameWrite{}, fmt.Errorf("write %s over %s on the %s row of %s: %w", to, from, write.table, issue, err)
		}
		written.Rows[write.table] = int(tag.RowsAffected())
	}
	var project string
	if err := tx.QueryRow(ctx, `select coalesce((select project from issues where key=$1),
		(select project from flow_runs where issue=$1 limit 1), '')`, issue).Scan(&project); err != nil {
		return RenameWrite{}, err
	}
	moved, err := renameOverdueCheckReceipts(ctx, tx, project, issue, from, to)
	if err != nil {
		return RenameWrite{}, err
	}
	written.Rows[RenameTableOverdueCheckReceipts] = moved
	if err := renameFlowRepository(ctx, tx, project, from, to, written.Rows); err != nil {
		return RenameWrite{}, err
	}
	return written, nil
}

func renameOverdueCheckReceipts(ctx context.Context, tx pgx.Tx, project, issue, from, to string) (int, error) {
	oldPrefix, newPrefix := overdueCheckReceiptPrefix(issue, from), overdueCheckReceiptPrefix(issue, to)
	if project == "" || oldPrefix == newPrefix {
		return 0, nil
	}
	var moved int
	if err := tx.QueryRow(ctx, `with moved as (
			delete from processed_events where source = $1 and starts_with(event_id, $2)
			returning event_id, processed_at),
		kept as (
			insert into processed_events (source, event_id, processed_at)
			select $1, $3 || substr(event_id, length($2) + 1), processed_at from moved
			on conflict (source, event_id) do update
			set processed_at = least(processed_events.processed_at, excluded.processed_at))
		select count(*) from moved`, postMergeCheckOverdueReceiptSource+strings.ToUpper(project), oldPrefix, newPrefix).Scan(&moved); err != nil {
		return 0, fmt.Errorf("rename the overdue-check receipts of %s from %s to %s: %w", issue, from, to, err)
	}
	return moved, nil
}

func RenameFlowRepository(ctx context.Context, tx pgx.Tx, project, from, to string) (RenameWrite, error) {
	written := RenameWrite{Rows: make(map[RenameTable]int)}
	if _, err := tx.Exec(ctx, `insert into flow_repo_renames (project, old_repo, current_repo)
		values ($1, lower($2), $3) on conflict (project, old_repo) do update
		set current_repo = excluded.current_repo where flow_repo_renames.current_repo <> excluded.current_repo`, project, from, to); err != nil {
		return RenameWrite{}, fmt.Errorf("record confirmed flow repository name for %s: %w", project, err)
	}
	err := renameFlowRepository(ctx, tx, project, from, to, written.Rows)
	return written, err
}

func renameFlowRepository(ctx context.Context, tx pgx.Tx, project, from, to string, rows map[RenameTable]int) error {
	tag, err := tx.Exec(ctx, `with moved as (
			delete from flow_merge_observations o where o.project=$1 and o.repo=lower($2)
			  and not exists (select 1 from issues i where i.project=o.project and i.key=o.issue
			    and (lower(i.repo)=lower($2) or lower(i.github_repo)=lower($2)))
			  and not exists (select 1 from pull_requests p where p.issue=o.issue and lower(p.repo)=lower($2))
			returning project, number, issue, first_recorded_at)
		insert into flow_merge_observations (project, repo, number, issue, first_recorded_at)
		select project, lower($3), number, issue, first_recorded_at from moved
		on conflict (project, repo, number) do update set first_recorded_at =
			least(flow_merge_observations.first_recorded_at, excluded.first_recorded_at)`, project, from, to)
	if err != nil {
		return fmt.Errorf("rename flow merge observations of %s: %w", project, err)
	}
	rows[RenameTableFlowObservations] = int(tag.RowsAffected())
	var legacy int
	if err := tx.QueryRow(ctx, `with moved as (
			delete from flow_legacy_repos where project=$1 and lower(repo)=lower($2)
			  and not exists (select 1 from issues i where i.project=$1
			    and (lower(i.repo)=lower($2) or lower(i.github_repo)=lower($2))) returning project),
		kept as (
			insert into flow_legacy_repos (project, repo) select distinct project, $3 from moved on conflict do nothing)
		select count(*) from moved`, project, from, to).Scan(&legacy); err != nil {
		return fmt.Errorf("rename legacy flow repositories of %s: %w", project, err)
	}
	rows[RenameTableFlowLegacyRepos] = legacy
	if _, err := tx.Exec(ctx, `delete from flow_repo_renames a where a.project=$1 and a.old_repo=lower($2)
		  and not exists (select 1 from issues i where i.project=a.project
		    and (lower(i.repo)=a.old_repo or lower(i.github_repo)=a.old_repo))
		  and not exists (select 1 from flow_runs r where r.project=a.project
		    and (lower(r.delivery_repo)=a.old_repo or lower(r.delivery_pr_repo)=a.old_repo))
		  and not exists (select 1 from flow_merge_observations o where o.project=a.project and o.repo=a.old_repo)
		  and not exists (select 1 from flow_legacy_repos l where l.project=a.project and lower(l.repo)=a.old_repo)`, project, from); err != nil {
		return fmt.Errorf("clear unused flow repository name for %s: %w", project, err)
	}
	return nil
}
