package record

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type pullRequestLinkKey struct {
	repo   string
	number int
}

// PullRequestLinkOwners records which link rows were visible before Dispatch confirmed a read.
type PullRequestLinkOwners map[pullRequestLinkKey]string

type pullRequestLinkOwnersKey struct{}

// WithPullRequestLinkOwners guards assignments of the confirmed links against concurrent writes.
func WithPullRequestLinkOwners(ctx context.Context, owners map[string]PullRequestLinkOwners) context.Context {
	return context.WithValue(ctx, pullRequestLinkOwnersKey{}, owners)
}

// PullRequestLinkOwnershipChanged asks reconciliation to read the affected issue again.
type PullRequestLinkOwnershipChanged struct{ Issue string }

func (e *PullRequestLinkOwnershipChanged) Error() string {
	return fmt.Sprintf("ownership of pull request links for %s changed during reconciliation", e.Issue)
}

type namedPullRequestLink struct {
	Repo     string  `json:"repo"`
	Number   int     `json:"number"`
	Previous *string `json:"previous"`
}

// ReadPullRequestLinkOwners reads the rows that a confirmed link write could replace.
func ReadPullRequestLinkOwners(ctx context.Context, tx pgx.Tx, links []PullRequestLink) (PullRequestLinkOwners, error) {
	given := make([]namedPullRequestLink, len(links))
	for i, link := range links {
		given[i] = namedPullRequestLink{Repo: link.Repo, Number: link.Number}
	}
	data, err := json.Marshal(given)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select lower(wanted.repo), wanted.number, coalesce(link.issue || ':' || link.xmin::text, '')
		from jsonb_to_recordset($1::jsonb) wanted(repo text, number integer)
		left join pull_request_links link on lower(link.repo) = lower(wanted.repo) and link.number = wanted.number`, data)
	if err != nil {
		return nil, fmt.Errorf("read pull request link owners: %w", err)
	}
	defer rows.Close()
	owners := make(PullRequestLinkOwners, len(links))
	for rows.Next() {
		var key pullRequestLinkKey
		var owner string
		if err := rows.Scan(&key.repo, &key.number, &owner); err != nil {
			return nil, fmt.Errorf("read pull request link owner: %w", err)
		}
		owners[key] = owner
	}
	return owners, rows.Err()
}

func (s *Postgres) ReplacePullRequestLinks(ctx context.Context, tx pgx.Tx, issue string, links []PullRequestLink) error {
	describe := fmt.Sprintf("replace the links of %s to pull requests", issue)
	confirmed, _ := ctx.Value(pullRequestLinkOwnersKey{}).(map[string]PullRequestLinkOwners)
	owners, guarded := confirmed[issue]
	given := make([]namedPullRequestLink, len(links))
	for at, link := range links {
		if link.Repo == "" || link.Number < 1 {
			return fmt.Errorf("%s: a link names a repository and a pull request; it names %q#%d", describe, link.Repo, link.Number)
		}
		given[at] = namedPullRequestLink{Repo: link.Repo, Number: link.Number}
		if guarded {
			owner, ok := owners[pullRequestLinkKey{repo: strings.ToLower(link.Repo), number: link.Number}]
			if !ok {
				return &PullRequestLinkOwnershipChanged{Issue: issue}
			}
			given[at].Previous = &owner
		}
	}
	encoded, err := json.Marshal(given)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	var changed int
	var matched bool
	if err := tx.QueryRow(ctx, `with given as (
			select distinct on (lower(repo), number) repo, number, previous
			from jsonb_to_recordset($2::jsonb) as link(repo text, number integer, previous text) order by lower(repo), number, repo),
		gone as (
			delete from pull_request_links stored where stored.issue = $1
				and not exists (select 1 from given where lower(given.repo) = lower(stored.repo) and given.number = stored.number)
			returning 1),
		written as (
			insert into pull_request_links (issue, repo, number) select $1, repo, number from given
			on conflict ((lower(repo)), number) do update set issue = excluded.issue, repo = excluded.repo, refused = '', told_at = null,
				cleared_read = false
			where pull_request_links.issue <> excluded.issue
			returning lower(new.repo) as repo, new.number, coalesce(old.issue || ':' || old.xmin::text, '') as previous)
		select (select count(*) from gone) + count(*),
			coalesce(bool_and(given.previous is null or written.previous = given.previous), true)
		from written join given on written.repo = lower(given.repo) and written.number = given.number`, issue, encoded).Scan(&changed, &matched); err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if !matched {
		return &PullRequestLinkOwnershipChanged{Issue: issue}
	}
	if changed > 0 {
		noteRecordWrite(ctx)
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
