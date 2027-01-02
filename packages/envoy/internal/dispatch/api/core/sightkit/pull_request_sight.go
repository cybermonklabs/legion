package sightkit

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/contracts/keyshape"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PullRequestSight is what the stored rows say to one viewer of a pull request or an issue of GitHub's.
// It is Hidden where an issue that the viewer does not see holds it by the stored head, links it, or is
// named in its title or its branch. An issue that the viewer sees takes nothing from that: a link of its
// own moves the stored issue, and the title stays. It is Held where an issue that the viewer sees holds
// it or links it. A link to a comment, a review or the files of it is one too.
type PullRequestSight struct {
	Hidden bool
	Held   bool
}

const gitHubItemOfLink = `substring(lower(link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$')`

var pullItemSuffixes = []string{"/pull/", "/issues/", ".git/pull/", ".git/issues/"}

func pullHeadMentionsSQL(head string) string {
	text := `coalesce(` + head + `.title, '') || ' ' || upper(coalesce(` + head + `.head_ref, ''))`
	return `select named.key[1] from regexp_matches((` + text + `) collate "C",
		'\m` + keyshape.IssueKeyShape + `\M', 'g') as named(key)`
}

func pullIssueLinksSQL(addresses string) string {
	return `from issue_external_links link
		where ` + gitHubItemOfLink + ` is not null
			and ` + gitHubItemOfLink + ` = any((select ` + addresses + `)::text[])`
}

// PullHeadsHiddenSQL finds the heads whose stored issue, link, title or branch
// names a hidden issue. It expects the caller's project_sight set and owner read.
// The issue lookup uses the key's collation after the mention regex uses "C".
func PullHeadsHiddenSQL(heads string) string {
	return `
		with addresses as materialized (
			select h.repo, h.number, lower(h.repo) || suffix || h.number as item
			from ` + heads + ` h cross join unnest(array[` + store.QuoteLiterals(pullItemSuffixes) + `]) suffix
		), named as materialized (
			select h.repo, h.number, h.issue_key from ` + heads + ` h where h.issue_key <> ''
			union all
			select a.repo, a.number, linked.issue_key from addresses a cross join lateral (
				select link.issue_key from issue_external_links link
				where ` + gitHubItemOfLink + ` is not null and ` + gitHubItemOfLink + ` = a.item offset 0
			) linked
			union all
			select h.repo, h.number, mentioned.issue_key from ` + heads + ` h
			cross join lateral (` + pullHeadMentionsSQL("h") + `) mentioned(issue_key)
		), hidden_keys as materialized (
			select keys.issue_key from (select distinct issue_key from named) keys
			left join lateral (
				select matched_issue.project_key from issues matched_issue
				where matched_issue.key = keys.issue_key collate "default" offset 0
			) held on true
			join project_sight p on p.key = coalesce(held.project_key, substring(keys.issue_key from '^(.*)-[^-]*$'))
			where not p.issue_visible
		)
		select distinct n.repo, n.number from named n join hidden_keys using (issue_key)`
}

var pullRequestIssuesSQL = `
	with wanted as (select * from unnest($1::text[], $2::integer[]) as ref(repo, number))
	select wanted.repo || '/pull/' || h.number, coalesce(h.issue_key, ''), array(` + pullHeadMentionsSQL("h") + `)
	from wanted join pull_request_heads h on lower(h.repo) = wanted.repo and h.number = wanted.number
	union
	select ` + gitHubItemOfLink + `, link.issue_key, '{}'::text[] ` + pullIssueLinksSQL("$3::text[]")

// RepositoryPullRequestSights reads the PullRequestSight of numbers in repository, which is owner/name in
// any letter case. A number that no row speaks of is not among them. It reads nothing, and answers none,
// for a viewer who sees every project.
func RepositoryPullRequestSights(ctx context.Context, q store.Queryer, viewer model.Viewer, repository string, numbers []int) (map[int]PullRequestSight, error) {
	pulls := make([]delivery.PullRequestKey, len(numbers))
	for i, number := range numbers {
		pulls[i] = delivery.PullRequestKey{Repo: repository, Number: number}
	}
	batched, err := PullRequestSights(ctx, q, viewer, pulls)
	if err != nil {
		return nil, err
	}
	sights := make(map[int]PullRequestSight, len(batched))
	for key, sight := range batched {
		sights[key.Number] = sight
	}
	return sights, nil
}

// PullRequestSights reads the PullRequestSight of pulls, in several repositories together, keyed by the
// repository spellings in pulls. A pull request that no row speaks of is not among them. It reads nothing,
// and answers none, for a viewer who sees every project. The search for links gets its addresses from a
// subselect, so that PostgreSQL plans it for a list whose length it does not know: it takes the index of
// the links where many are stored, and reads each link once where few are. Planned for the addresses of
// 50 numbers, it would read every link also where thousands are stored.
func PullRequestSights(ctx context.Context, q store.Queryer, viewer model.Viewer, pulls []delivery.PullRequestKey) (map[delivery.PullRequestKey]PullRequestSight, error) {
	if access.SeesEveryRow(viewer) || len(pulls) == 0 {
		return nil, nil
	}
	defer AuthTimeOf(ctx).Span()()
	repos, numbers := make([]string, len(pulls)), make([]int, len(pulls))
	addresses := make([]string, 0, len(pullItemSuffixes)*len(pulls))
	canonical := make(map[string]delivery.PullRequestKey, cap(addresses))
	for i, pull := range pulls {
		repos[i], numbers[i] = strings.ToLower(pull.Repo), pull.Number
		for _, form := range pullItemSuffixes {
			address := fmt.Sprintf("%s%s%d", repos[i], form, pull.Number)
			addresses = append(addresses, address)
			canonical[address] = delivery.PullRequestKey{Repo: repos[i], Number: pull.Number}
		}
	}
	rows, err := q.Query(ctx, pullRequestIssuesSQL, repos, numbers, addresses)
	if err != nil {
		return nil, fmt.Errorf("read the issues of pull requests: %w", err)
	}
	var (
		address, holder string
		mentions        []string
		keys            []string
		held, named     = map[delivery.PullRequestKey][]string{}, map[delivery.PullRequestKey][]string{}
	)
	if _, err := pgx.ForEachRow(rows, []any{&address, &holder, &mentions}, func() error {
		key := canonical[address]
		if holder != "" {
			held[key] = append(held[key], holder)
			keys = append(keys, holder)
		}
		named[key] = append(named[key], mentions...)
		keys = append(keys, mentions...)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the issues of pull requests: %w", err)
	}
	seenKeys, err := seenIssueKeysOf(ctx, q, viewer, keys)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(seenKeys))
	for _, key := range seenKeys {
		seen[key] = true
	}
	sights := make(map[delivery.PullRequestKey]PullRequestSight, len(named))
	for _, pull := range pulls {
		key := delivery.PullRequestKey{Repo: strings.ToLower(pull.Repo), Number: pull.Number}
		mentions, known := named[key]
		if !known {
			continue
		}
		var sight PullRequestSight
		for _, issue := range held[key] {
			sight.Hidden, sight.Held = sight.Hidden || !seen[issue], sight.Held || seen[issue]
		}
		for _, issue := range mentions {
			sight.Hidden = sight.Hidden || !seen[issue]
		}
		sights[pull] = sight
	}
	return sights, nil
}

// NamesHiddenIssue reports whether title or branch, those of a pull request or an issue of GitHub's,
// names an issue that viewer does not see. It reads nothing for a viewer who sees every project.
func NamesHiddenIssue(ctx context.Context, q store.Queryer, viewer model.Viewer, title, branch string) (bool, error) {
	keys := attributiontext.Keys(title, strings.ToUpper(branch))
	if access.SeesEveryRow(viewer) || len(keys) == 0 {
		return false, nil
	}
	defer AuthTimeOf(ctx).Span()()
	seen, err := seenIssueKeysOf(ctx, q, viewer, keys)
	return len(seen) < len(keys), err
}
