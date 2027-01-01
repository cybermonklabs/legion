package record

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type pullRequestLinkKey struct {
	repo   string
	number int
}

// PullRequestLinkVersions records ownership versions before Dispatch confirms a read.
type PullRequestLinkVersions map[pullRequestLinkKey]int64

type pullRequestLinkVersionsKey struct{}

// WithPullRequestLinkVersions guards the confirmed assignments against concurrent ownership changes.
func WithPullRequestLinkVersions(ctx context.Context, versions map[string]PullRequestLinkVersions) context.Context {
	return context.WithValue(ctx, pullRequestLinkVersionsKey{}, versions)
}

// ConfirmedPullRequestLinkVersions gives the versions sampled before this issue's confirmation.
func ConfirmedPullRequestLinkVersions(ctx context.Context, issue string) (PullRequestLinkVersions, bool) {
	confirmed, _ := ctx.Value(pullRequestLinkVersionsKey{}).(map[string]PullRequestLinkVersions)
	expected, guarded := confirmed[issue]
	return expected, guarded
}

// PullRequestLinkOwnershipChanged asks reconciliation to read the affected issue again.
type PullRequestLinkOwnershipChanged struct{ Issue string }

func (e *PullRequestLinkOwnershipChanged) Error() string {
	return fmt.Sprintf("ownership of pull request links for %s changed during reconciliation", e.Issue)
}

type namedPullRequestLink struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
}

// ReadPullRequestLinkVersions reads the versions of the links that a confirmed read could assign.
func ReadPullRequestLinkVersions(ctx context.Context, tx pgx.Tx, links []PullRequestLink) (PullRequestLinkVersions, error) {
	given := make([]namedPullRequestLink, len(links))
	for i, link := range links {
		given[i] = namedPullRequestLink{Repo: link.Repo, Number: link.Number}
	}
	data, err := json.Marshal(given)
	if err != nil {
		return nil, err
	}
	return readPullRequestLinkVersions(ctx, tx, data)
}

func readPullRequestLinkVersions(ctx context.Context, tx pgx.Tx, data []byte) (PullRequestLinkVersions, error) {
	rows, err := tx.Query(ctx, `select lower(wanted.repo), wanted.number, coalesce(link.version, 0)
		from jsonb_to_recordset($1::jsonb) wanted(repo text, number integer)
		left join pull_request_link_versions link on link.repo = lower(wanted.repo) and link.number = wanted.number`, data)
	if err != nil {
		return nil, fmt.Errorf("read pull request link versions: %w", err)
	}
	defer rows.Close()
	versions := make(PullRequestLinkVersions)
	for rows.Next() {
		var key pullRequestLinkKey
		var version int64
		if err := rows.Scan(&key.repo, &key.number, &version); err != nil {
			return nil, fmt.Errorf("read pull request link version: %w", err)
		}
		versions[key] = version
	}
	return versions, rows.Err()
}

func (s *Postgres) ReplacePullRequestLinks(ctx context.Context, tx pgx.Tx, issue string, links []PullRequestLink) error {
	describe := fmt.Sprintf("replace the links of %s to pull requests", issue)
	expected, guarded := ConfirmedPullRequestLinkVersions(ctx, issue)
	given := make([]namedPullRequestLink, len(links))
	for at, link := range links {
		if link.Repo == "" || link.Number < 1 {
			return fmt.Errorf("%s: a link names a repository and a pull request; it names %q#%d", describe, link.Repo, link.Number)
		}
		given[at] = namedPullRequestLink{Repo: link.Repo, Number: link.Number}
	}
	encoded, err := json.Marshal(given)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	var changed int
	var writtenJSON []byte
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
			returning lower(repo) as repo, number)
		select (select count(*) from gone) + count(*), coalesce(jsonb_agg(written), '[]'::jsonb)
		from written`, issue, encoded).Scan(&changed, &writtenJSON); err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if guarded {
		// The link write locks every desired row, even where its owner stays the same.
		// Read the versions in a new statement, then subtract our own ownership changes.
		current, err := readPullRequestLinkVersions(ctx, tx, encoded)
		if err != nil {
			return err
		}
		var written []namedPullRequestLink
		if err := json.Unmarshal(writtenJSON, &written); err != nil {
			return fmt.Errorf("%s: read the keys it wrote: %w", describe, err)
		}
		for _, link := range written {
			current[pullRequestLinkKey{repo: link.Repo, number: link.Number}]--
		}
		if !maps.Equal(current, expected) {
			return &PullRequestLinkOwnershipChanged{Issue: issue}
		}
		// A later confirmation also invalidates an older read if the owner stays the same.
		// The ownership trigger already advanced the other keys.
		if len(written) < len(current) {
			if _, err := tx.Exec(ctx, `insert into pull_request_link_versions (repo, number, version)
				select distinct lower(wanted.repo), wanted.number, 1
				from jsonb_to_recordset($1::jsonb) wanted(repo text, number integer)
				left join jsonb_to_recordset($2::jsonb) written(repo text, number integer)
					on written.repo = lower(wanted.repo) and written.number = wanted.number
				where written.repo is null
				order by lower(wanted.repo), wanted.number
				on conflict (repo, number) do update set version = pull_request_link_versions.version + 1`,
				encoded, writtenJSON); err != nil {
				return fmt.Errorf("%s: record unchanged confirmations: %w", describe, err)
			}
		}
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
