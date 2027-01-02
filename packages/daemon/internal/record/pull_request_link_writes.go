package record

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// OwnLinkWrite reports conflicts and the association changes left in the transaction.
// Freed requires rolling back the whole write, including removals.
type OwnLinkWrite struct {
	Held, Freed    []PullRequestLink
	Removed, Added []PullRequestLink
}

// TakePullRequestKeys holds the existing association locks in ascending number order.
func TakePullRequestKeys(ctx context.Context, tx pgx.Tx, numbers []int) error {
	if len(numbers) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `select legion_take_pull_request_keys($1::int[])`, numbers); err != nil {
		return fmt.Errorf("lock pull request numbers: %w", err)
	}
	return nil
}

// LockPullRequestLinkWrites locks the numbers that can change before it locks the issue.
// It checks the set again under the issue lock because another writer could have added a link
// after the preliminary read. That transaction must retry with the full set of numbers.
func (s *Postgres) LockPullRequestLinkWrites(ctx context.Context, tx pgx.Tx, issue string, desired []int) error {
	held, err := pullRequestLinkNumbers(ctx, tx, issue)
	if err != nil {
		return err
	}
	locked := append(held, desired...)
	if err := TakePullRequestKeys(ctx, tx, locked); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `select key from issues where key = $1 for no key update`, issue); err != nil {
		return fmt.Errorf("lock the owner of %s's pull request links: %w", issue, err)
	}
	current, err := pullRequestLinkNumbers(ctx, tx, issue)
	if err != nil {
		return err
	}
	for _, number := range current {
		if !slices.Contains(locked, number) {
			return fmt.Errorf("pull request number %d appeared on %s after reading its link lock set", number, issue)
		}
	}
	return nil
}

func pullRequestLinkNumbers(ctx context.Context, tx pgx.Tx, key string) ([]int, error) {
	rows, err := tx.Query(ctx, `select distinct number from pull_request_links where issue = $1`, key)
	if err != nil {
		return nil, fmt.Errorf("read pull request numbers of %s: %w", key, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[int])
}

const decodedLinkKeys = `select distinct on (lower(repo), number) repo, number
	from jsonb_to_recordset($2::jsonb) as link(repo text, number integer) order by lower(repo), number, repo`

const markReleasedLinks = `insert into processed_events (source, event_id, link_freed_seq)
	select 'pull-request-link-freed', lower(repo) || '#' || number, ` + nextLinkOrder + `
	from (select distinct lower(repo) as repo, number from released) as keys order by number, repo
	on conflict (source, event_id) do update set
	link_freed_seq = greatest(processed_events.link_freed_seq, excluded.link_freed_seq), processed_at = now()`

const invalidateLinkRevisions = `update issues set links_owed_seq = greatest(links_owed_seq, links_seq, 1), links_seq = 0`

func encodePullRequestLinkKeys(links []PullRequestLink) ([]byte, error) {
	given := make([]namedPullRequestLink, len(links))
	for at, link := range links {
		if link.Repo == "" || link.Number < 1 {
			return nil, fmt.Errorf("a link names a repository and a pull request; it names %q#%d", link.Repo, link.Number)
		}
		given[at] = namedPullRequestLink{Repo: link.Repo, Number: link.Number}
	}
	return json.Marshal(given)
}

// ReplaceOwnPullRequestLinks removes obsolete links even when another issue holds a desired link.
// It keeps additions only if none of the desired links is held or was freed since the read.
// The check needs a fresh snapshot because another transaction can free a key while the insert waits.
func (s *Postgres) ReplaceOwnPullRequestLinks(ctx context.Context, tx pgx.Tx, issue string, links []PullRequestLink,
	partner func(string) (string, bool), ticket int64,
) (OwnLinkWrite, error) {
	var isolation string
	if err := tx.QueryRow(ctx, `select current_setting('transaction_isolation')`).Scan(&isolation); err != nil {
		return OwnLinkWrite{}, err
	}
	if isolation != "read committed" || ticket <= 0 {
		return OwnLinkWrite{}, fmt.Errorf("replace %s's own links requires read committed and a positive read ticket", issue)
	}
	if partner != nil {
		var err error
		links, err = s.keepOwnLinkSpellings(ctx, tx, issue, links, partner)
		if err != nil {
			return OwnLinkWrite{}, err
		}
	}
	given, err := encodePullRequestLinkKeys(links)
	if err != nil {
		return OwnLinkWrite{}, err
	}
	removed, err := readPullRequestLinks(ctx, tx, "remove links of "+issue, `with given as (`+decodedLinkKeys+`),
		gone as (delete from pull_request_links stored where stored.issue = $1 and not exists (
			select 1 from given where lower(given.repo) = lower(stored.repo) and given.number = stored.number
		) returning `+pullRequestLinkColumns+`),
		released as (select repo, number from gone), marked as (`+markReleasedLinks+`)
		select `+pullRequestLinkColumns+` from gone order by number, repo`, issue, given)
	if err != nil {
		return OwnLinkWrite{}, err
	}
	attach, err := tx.Begin(ctx)
	if err != nil {
		return OwnLinkWrite{}, err
	}
	defer attach.Rollback(ctx)
	added, err := readPullRequestLinks(ctx, attach, "attach links of "+issue, `with given as (`+decodedLinkKeys+`)
		insert into pull_request_links (issue, repo, number) select $1, repo, number from given order by number, lower(repo)
		on conflict ((lower(repo)), number) do nothing returning `+pullRequestLinkColumns, issue, given)
	if err != nil {
		return OwnLinkWrite{}, err
	}
	write, err := checkOwnLinkWrite(ctx, attach, issue, links, partner, ticket, OwnLinkWrite{Removed: removed, Added: added})
	if err != nil {
		return OwnLinkWrite{}, err
	}
	if len(write.Held)+len(write.Freed) != 0 {
		write.Added = nil
		return write, attach.Rollback(ctx)
	}
	return write, attach.Commit(ctx)
}

func (s *Postgres) keepOwnLinkSpellings(ctx context.Context, tx pgx.Tx, issue string, links []PullRequestLink,
	partner func(string) (string, bool),
) ([]PullRequestLink, error) {
	if len(links) == 0 {
		return links, nil
	}
	before, err := s.PullRequestLinksOf(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	given := slices.Clone(links)
	for at, link := range given {
		alias, ok := partner(link.Repo)
		if !ok || slices.ContainsFunc(before, func(pr PullRequestLink) bool {
			return pr.Number == link.Number && strings.EqualFold(pr.Repo, link.Repo)
		}) {
			continue
		}
		for _, old := range before {
			if old.Number == link.Number && strings.EqualFold(old.Repo, alias) {
				given[at].Repo = old.Repo
				break
			}
		}
	}
	return given, nil
}

func checkOwnLinkWrite(ctx context.Context, tx pgx.Tx, issue string, desired []PullRequestLink,
	partner func(string) (string, bool), ticket int64, result OwnLinkWrite,
) (OwnLinkWrite, error) {
	wanted, err := encodePullRequestLinkKeys(withLinkAliases(desired, partner))
	if err != nil {
		return OwnLinkWrite{}, err
	}
	added, err := encodePullRequestLinkKeys(withLinkAliases(result.Added, partner))
	if err != nil {
		return OwnLinkWrite{}, err
	}
	rows, err := tx.Query(ctx, `select true, l.issue, l.repo, l.number from pull_request_links l where l.issue <> $1 and exists (
			select 1 from jsonb_to_recordset($2::jsonb) w(repo text, number integer)
			where lower(w.repo) = lower(l.repo) and w.number = l.number)
		union all
		select false, $1, a.repo, a.number from (select distinct lower(repo) as repo, number
			from jsonb_to_recordset($3::jsonb) a(repo text, number integer)) a join processed_events p
			on p.source = 'pull-request-link-freed' and p.event_id = a.repo || '#' || a.number
		where p.link_freed_seq > $4 order by 3, 4`, issue, wanted, added, ticket)
	if err != nil {
		return OwnLinkWrite{}, fmt.Errorf("check holders and frees of %s's desired links: %w", issue, err)
	}
	defer rows.Close()
	for rows.Next() {
		var held bool
		var link PullRequestLink
		if err := rows.Scan(&held, &link.Issue, &link.Repo, &link.Number); err != nil {
			return OwnLinkWrite{}, err
		}
		if held {
			result.Held = append(result.Held, link)
		} else {
			result.Freed = append(result.Freed, link)
		}
	}
	return result, rows.Err()
}

func withLinkAliases(links []PullRequestLink, partner func(string) (string, bool)) []PullRequestLink {
	if partner == nil {
		return links
	}
	all := slices.Clone(links)
	for _, link := range links {
		if name, ok := partner(link.Repo); ok {
			link.Repo = name
			all = append(all, link)
		}
	}
	return all
}

// NoteOwnLinkWrite records that a successful replacement changed association rows.
func NoteOwnLinkWrite(ctx context.Context, links OwnLinkWrite) {
	if len(links.Added)+len(links.Removed) != 0 {
		noteRecordWrite(ctx)
	}
}
