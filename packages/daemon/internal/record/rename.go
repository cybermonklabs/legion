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
	RenameTableIssues              RenameTable = "issues"
	RenameTablePullRequests        RenameTable = "pull_requests"
	RenameTableClearedPullRequests RenameTable = "cleared_pull_requests"
	RenameTableProductionChecks    RenameTable = "production_checks"
	RenameTableRepoNotes           RenameTable = "repo_notes"
	RenameTableMergeSnapshot       RenameTable = "merge_snapshot"
	RenameTablePullRequestLinks    RenameTable = "pull_request_links"
	RenameTableOutbox              RenameTable = "outbox"
	RenameTableReviewAssignments   RenameTable = "review_assignments"
	RenameTableCloseComments       RenameTable = "close_comments"
)

var RenameTables = []RenameTable{RenameTableIssues, RenameTablePullRequests, RenameTableClearedPullRequests, RenameTableProductionChecks,
	RenameTableRepoNotes, RenameTableMergeSnapshot, RenameTablePullRequestLinks, RenameTableOutbox, RenameTableReviewAssignments,
	RenameTableCloseComments}

var renamedPayloadKinds = builtSQL("'" + strings.Join([]string{string(OutboxKindMergeQueueRead), string(OutboxKindMergeQueueRemoval),
	string(OutboxKindConflictConfirm), string(OutboxKindMergeForward),
	string(OutboxKindPullRequestLinkRead), string(OutboxKindPullRequestBranchRead), string(OutboxKindStackedCarryRead)}, "', '") + "'")

type RenameCandidate struct {
	Issue     string
	Rows      map[RenameTable]int
	Spellings []string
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
		{RenameTableReviewAssignments, `select a.issue, a.repo, ''::text from review_assignments a join issues i on i.key = a.issue
			where i.project = $1 and lower(a.repo) = lower($2) and ($3::text[] is null or a.issue = any($3))`},
		{RenameTableCloseComments, `select c.issue, c.repo, ''::text from close_comments c join issues i on i.key = c.issue
			where i.project = $1 and lower(c.repo) = lower($2) and ($3::text[] is null or c.issue = any($3))`},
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
	} {
		tag, err := tx.Exec(ctx, write.sql, issue, from, to)
		if err != nil {
			return RenameWrite{}, fmt.Errorf("write %s over %s on the %s row of %s: %w", to, from, write.table, issue, err)
		}
		written.Rows[write.table] = int(tag.RowsAffected())
	}
	moved, err := renameCloseComments(ctx, tx, issue, from, to)
	if err != nil {
		return RenameWrite{}, err
	}
	written.Rows[RenameTableCloseComments] = moved
	return written, nil
}
