package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
<<<<<<< HEAD
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
||||||| merged common ancestors
=======

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/treelock"
>>>>>>> refs/ft/11862-parent-sg6
)

// The links of each issue to pull requests (PullRequestLink) are the table pull_request_links
// (migration 20261204192929), keyed by the pull request's repository and number, with a unique
// index on the lowered repository and the number that each write and read of one link keys on, as
// the reads of pull_requests do (a link names a repository as its URL spells it, or as its issue's
// record does where the URL names the issue's own repository by the other name of a configured
// rename: PullRequestLink.Repo), and an index on the issue that the reads and the replacement of an
// issue's links key on.

// ReplacePullRequestLinks deletes each link of issue that links does not name, and writes each of
// links that the record does not hold for issue, taken, untold and unread, in one statement. A link
// that stays keeps its row as it stands, its refusal, its told mark, its mark of a clear's read and
// its spelling. A link another issue holds moves to issue, taken, untold and unread. A link that
// names no repository or no pull request is refused before anything is written. It keeps the mark
// of a record write where a link was deleted or written (RecordsWritten).
func (s *Postgres) ReplacePullRequestLinks(ctx context.Context, tx pgx.Tx, issue string, links []PullRequestLink) error {
	describe := fmt.Sprintf("replace the links of %s to pull requests", issue)
	type named struct {
		Repo   string `json:"repo"`
		Number int    `json:"number"`
	}
	given := make([]named, len(links))
	for at, link := range links {
		if link.Repo == "" || link.Number < 1 {
			return fmt.Errorf("%s: a link names a repository and a pull request; it names %q#%d", describe, link.Repo, link.Number)
		}
		given[at] = named{Repo: link.Repo, Number: link.Number}
	}
	encoded, err := json.Marshal(given)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	var changed int
	var previousOwners []string
	if err := tx.QueryRow(ctx, `with given as (
			select distinct on (lower(repo), number) repo, number
			from jsonb_to_recordset($2::jsonb) as link(repo text, number integer) order by lower(repo), number, repo),
		moved_from as (
			select distinct stored.issue from pull_request_links stored
			join given on lower(given.repo) = lower(stored.repo) and given.number = stored.number
			where stored.issue <> $1),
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
		select (select count(*) from gone) + (select count(*) from written),
			array(select issue from moved_from)`, issue, encoded).Scan(&changed, &previousOwners); err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if changed > 0 {
		noteRecordWrite(ctx)
		pg.TouchIssue(ctx, issue)
		for _, previous := range previousOwners {
			pg.TouchIssue(ctx, previous)
		}
	}
	return nil
}

// pullRequestLinkColumns are the columns of a pull_request_links row, in PullRequestLink's order.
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

// LinkedPullRequestRows reads the recorded PRs of accepted links in one statement. Prefer the
// link's named repository before its configured partner, even when that row is closed or belongs
// to another issue: the workflow judges whether the selected row holds the close.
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

// readPullRequestLinks is each link query selects, naming the read in any failure as describe.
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

func (s *Postgres) SetPullRequestLinkTold(ctx context.Context, tx pgx.Tx, repo string, number int, at *time.Time) error {
	tag, err := tx.Exec(ctx, `update pull_request_links set told_at = $3 where lower(repo) = lower($1) and number = $2`, repo, number, at)
	if err != nil {
		return fmt.Errorf("mark the link of %s#%d told: %w", repo, number, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) SetPullRequestLinkRefused(ctx context.Context, tx pgx.Tx, repo string, number int, refused LinkRefusal) error {
	var issue string
	err := tx.QueryRow(ctx, `update pull_request_links set refused = $3 where lower(repo) = lower($1) and number = $2 returning issue`,
		repo, number, string(refused)).Scan(&issue)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("write the refusal %q of the link of %s#%d: %w", refused, repo, number, err)
	}
	noteRecordWrite(ctx)
	pg.TouchIssue(ctx, issue)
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
