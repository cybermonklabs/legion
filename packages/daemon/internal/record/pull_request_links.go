package record

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type incomingPullRequestLink struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
}

func (s *Postgres) ReplacePullRequestLinks(ctx context.Context, tx pgx.Tx, issue string, links []PullRequestLink) error {
	describe := fmt.Sprintf("replace the links of %s to pull requests", issue)
	numbers := make([]int, 0, len(links))
	given := make([]incomingPullRequestLink, len(links))
	for at, link := range links {
		if link.Repo == "" || link.Number < 1 {
			return fmt.Errorf("%s: a link names a repository and a pull request; it names %q#%d", describe, link.Repo, link.Number)
		}
		numbers = append(numbers, link.Number)
		given[at] = incomingPullRequestLink{Repo: link.Repo, Number: link.Number}
	}
	if err := lockMergeDependencyPullRequests(ctx, tx, numbers); err != nil {
		return err
	}
	encoded, err := json.Marshal(given)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	var changed int
	if err := tx.QueryRow(ctx, `with given as (
			select distinct on (lower(repo), number) repo, number
			from jsonb_to_recordset($2::jsonb) as link(repo text, number integer) order by lower(repo), number, repo),
		gone as (
			delete from pull_request_links stored where stored.issue = $1
				and not exists (select 1 from given where lower(given.repo) = lower(stored.repo) and given.number = stored.number)
			returning 1),
		written as (
			insert into pull_request_links (issue, repo, number) select $1, repo, number from given
			on conflict ((lower(repo)), number) do update set issue = excluded.issue, repo = excluded.repo, refused = '', told_at = null,
				cleared_read = false
			where pull_request_links.issue <> excluded.issue
			returning 1)
		select (select count(*) from gone) + (select count(*) from written)`, issue, encoded).Scan(&changed); err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if changed > 0 {
		noteRecordWrite(ctx)
	}
	return nil
}

func (s *Postgres) ObserveLinkedPullRequestIdentity(ctx context.Context, tx pgx.Tx, issue, repo string, number int, githubID int64) error {
	if githubID <= 0 {
		return nil
	}
	if err := lockMergeDependencyPullRequests(ctx, tx, []int{number}); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `insert into pull_request_link_identities (issue, repo, number, github_pull_id)
		values ($1, lower($2), $3, $4)
		on conflict (issue, repo, number) do update set github_pull_id = excluded.github_pull_id
		where pull_request_link_identities.github_pull_id <> excluded.github_pull_id`, issue, repo, number, githubID)
	if err != nil {
		return fmt.Errorf("record the GitHub identity of %s's linked pull request %s#%d: %w", issue, repo, number, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) HasVerifiedDependencyWithNumber(ctx context.Context, tx pgx.Tx, number int) (bool, error) {
	if err := lockMergeDependencyPullRequests(ctx, tx, []int{number}); err != nil {
		return false, err
	}
	var needed bool
	err := tx.QueryRow(ctx, `select exists (select 1 from github_pull_request_merge_dependencies where number = $1)`, number).Scan(&needed)
	if err != nil {
		return false, fmt.Errorf("check for a merge dependency with GitHub pull request number %d: %w", number, err)
	}
	return needed, nil
}

func IsVerifiedPullRequestMergeDependency(ctx context.Context, tx pgx.Tx, githubID int64) (bool, error) {
	var dependency bool
	err := tx.QueryRow(ctx, `select exists (select 1 from github_pull_request_merge_dependencies where github_pull_id = $1)`, githubID).Scan(&dependency)
	if err != nil {
		return false, fmt.Errorf("read the prerequisite designation of GitHub pull request ID %d: %w", githubID, err)
	}
	return dependency, nil
}

func lockMergeDependencyPullRequests(ctx context.Context, tx pgx.Tx, numbers []int) error {
	if len(numbers) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `select legion_take_pull_request_keys($1::int[])`, numbers); err != nil {
		return fmt.Errorf("lock pull requests for merge dependency recording: %w", err)
	}
	return nil
}

const pullRequestLinkColumns = "issue, repo, number, refused, told_at, cleared_read"

func (s *Postgres) PullRequestLinksOf(ctx context.Context, tx pgx.Tx, issue string) ([]PullRequestLink, error) {
	return readPullRequestLinks(ctx, tx, fmt.Sprintf("read the links of %s to pull requests", issue),
		"select "+pullRequestLinkColumns+" from pull_request_links where issue = $1 order by lower(repo), number", issue)
}

func (s *Postgres) PullRequestLinksWithRows(ctx context.Context, tx pgx.Tx) ([]LinkWithRow, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	const describe = "read the links of every issue to pull requests, with the rows of their pull requests"
	rows, err := tx.Query(ctx, `select l.issue, l.repo, l.number, l.refused, l.told_at, l.cleared_read, coalesce(p.repo, ''), coalesce(p.branch, '')
		from pull_request_links l left join pull_requests p on lower(p.repo) = lower(l.repo) and p.number = l.number and p.issue = l.issue
		order by lower(l.repo), l.number`)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	links, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (LinkWithRow, error) {
		var link LinkWithRow
		err := row.Scan(&link.Issue, &link.Repo, &link.Number, &link.Refused, &link.ToldAt, &link.ClearedRead, &link.RowRepo, &link.RowBranch)
		return link, err
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return links, nil
}

type LinkedPullRequestRow struct {
	LinkIssue, Issue, Repo string
	Number                 int
	State                  PullRequestState
	HeadUpdatedAt          time.Time
}

func LinkedPullRequestRows(ctx context.Context, tx pgx.Tx, issues []string, renames ghrepo.Renames) ([]LinkedPullRequestRow, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	pairs := renames.Pairs()
	names, partners := make([]string, 0, 2*len(pairs)), make([]string, 0, 2*len(pairs))
	for _, pair := range pairs {
		from, to := pair.From.String(), pair.To.String()
		names, partners = append(names, from, to), append(partners, to, from)
	}
	const describe = "read the pull requests named by the issues' accepted links"
	rows, err := tx.Query(ctx, `select l.issue, pr.issue, pr.repo, l.number, pr.state, pr.head_updated_at
		from pull_request_links l
		left join unnest($2::text[], $3::text[]) as alias (repo, partner) on lower(alias.repo) = lower(l.repo)
		join lateral (
			select issue, repo, state, head_updated_at from pull_requests
			where number = l.number and lower(repo) in (lower(l.repo), lower(alias.partner))
			order by lower(repo) = lower(l.repo) desc limit 1
		) pr on true
		where l.issue = any($1) and l.refused = $4
		order by l.issue, lower(l.repo), l.number`, issues, names, partners, string(LinkRefusedNone))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (LinkedPullRequestRow, error) {
		var pr LinkedPullRequestRow
		err := row.Scan(&pr.LinkIssue, &pr.Issue, &pr.Repo, &pr.Number, &pr.State, &pr.HeadUpdatedAt)
		return pr, err
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return found, nil
}

func (s *Postgres) PullRequestLinkOf(ctx context.Context, tx pgx.Tx, repo string, number int) (*PullRequestLink, error) {
	links, err := readPullRequestLinks(ctx, tx, fmt.Sprintf("read the link of %s#%d", repo, number),
		"select "+pullRequestLinkColumns+" from pull_request_links where lower(repo) = lower($1) and number = $2", repo, number)
	if err != nil || len(links) == 0 {
		return nil, err
	}
	return &links[0], nil
}

func readPullRequestLinks(ctx context.Context, tx pgx.Tx, describe, query string, args ...any) ([]PullRequestLink, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	links, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (PullRequestLink, error) {
		var link PullRequestLink
		err := row.Scan(&link.Issue, &link.Repo, &link.Number, &link.Refused, &link.ToldAt, &link.ClearedRead)
		return link, err
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return links, nil
}

func (s *Postgres) MarkPullRequestMergeDependency(ctx context.Context, tx pgx.Tx, issue, repo string, number int, githubID int64) (bool, error) {
	if err := lockMergeDependencyPullRequests(ctx, tx, []int{number}); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `insert into pull_request_merge_dependency_ids (issue, repo, number, github_pull_id)
		select issue, lower(repo), number, $4 from pull_request_links
		where issue = $1 and lower(repo) = lower($2) and number = $3 and refused = ''
			and not exists (select 1 from pull_request_link_identities seen
				where seen.issue = $1 and seen.repo = lower($2) and seen.number = $3
					and seen.github_pull_id <> $4)
		for update
		on conflict (issue, github_pull_id) do update set repo = excluded.repo, number = excluded.number`, issue, repo, number, githubID)
	if err != nil {
		return false, fmt.Errorf("mark %s as depending on the merge of %s#%d: %w", issue, repo, number, err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `insert into github_pull_request_merge_dependencies (github_pull_id, number)
		values ($1, $2) on conflict (github_pull_id) do nothing`, githubID, number); err != nil {
		return false, fmt.Errorf("store GitHub pull request ID %d as a merge dependency: %w", githubID, err)
	}
	noteRowsWritten(ctx, tag)
	return true, nil
}

func (s *Postgres) PullRequestMergeDependencies(ctx context.Context, tx pgx.Tx, issue string) ([]PullRequestMergeDependency, error) {
	rows, err := tx.Query(ctx, `select repo, number from verified_pull_request_merge_dependencies where issue = $1`, issue)
	if err != nil {
		return nil, fmt.Errorf("read the pull request merge dependencies of %s: %w", issue, err)
	}
	dependencies, err := pgx.CollectRows(rows, pgx.RowToStructByPos[PullRequestMergeDependency])
	if err != nil {
		return nil, fmt.Errorf("read the pull request merge dependencies of %s: %w", issue, err)
	}
	return dependencies, nil
}

func (s *Postgres) SetPullRequestLinkTold(ctx context.Context, tx pgx.Tx, repo string, number int, at *time.Time) error {
	tag, err := tx.Exec(ctx, `update pull_request_links set told_at = $3 where lower(repo) = lower($1) and number = $2`, repo, number, at)
	if err != nil {
		return fmt.Errorf("mark the link of %s#%d told: %w", repo, number, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) SetPullRequestLinkRefused(ctx context.Context, tx pgx.Tx, repo string, number int, refused LinkRefusal) error {
	tag, err := tx.Exec(ctx, `update pull_request_links set refused = $3 where lower(repo) = lower($1) and number = $2`, repo, number, string(refused))
	if err != nil {
		return fmt.Errorf("write the refusal %q of the link of %s#%d: %w", refused, repo, number, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) MarkPullRequestLinkClearedRead(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	tag, err := tx.Exec(ctx, `update pull_request_links set cleared_read = true where lower(repo) = lower($1) and number = $2 and not cleared_read`,
		repo, number)
	if err != nil {
		return fmt.Errorf("mark the link of %s#%d read with nothing recorded: %w", repo, number, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) ClearEarlierRunPullRequest(ctx context.Context, tx pgx.Tx, issue, repo string, number int) error {
	const selects = "issue = $1 and lower(repo) = lower($2) and number = $3"
	describe := fmt.Sprintf("clear pull request %s#%d of %s, which GitHub merged or closed before the run began", repo, number, issue)
	var held bool
	if err := tx.QueryRow(ctx, "select exists (select 1 from pull_requests where "+selects+")", issue, repo, number).Scan(&held); err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if !held {
		return nil
	}
	if err := s.clearPullRequests(ctx, tx, selects, describe, "", 0, issue, repo, number); err != nil {
		return err
	}
	noteIssueWrite(ctx, issue)
	return nil
}
