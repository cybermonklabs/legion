package sightkit

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PullRequestSight is what the stored rows say to one viewer of a pull request or an issue of GitHub's.
// It is Hidden where an issue that the viewer does not see holds it by the stored head, links it, or is
// named in its title or its branch. An issue that the viewer sees takes nothing from that: a link of its
// own moves the stored issue, and the title stays. It is Held where an issue that the viewer sees holds
// it or links it. A link to a comment, a review or the files of it is one too. A row under another name of
// the repository than the asked one only hides, since that name may have been another repository's before.
type PullRequestSight struct {
	Hidden bool
	Held   bool
}

const (
	gitHubItemOfLink = `substring(lower(link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$')`

	pullRequestIssuesSQL = `
	with names as materialized (select asked, name from public.pull_request_repository_names($1::text[])),
	wanted as materialized (
		select ref.repo, ref.number, names.name, names.name = ref.repo as own
		from (select distinct repo, number from unnest($1::text[], $2::integer[]) as given(repo, number)) ref join names on names.asked = ref.repo
	),
	addresses as materialized (
		select repo, number, own, name || form.page || number as address
		from wanted cross join (values ('/pull/'), ('/issues/'), ('.git/pull/'), ('.git/issues/')) form(page)
	),
	links as materialized (
		select ` + gitHubItemOfLink + ` as address, link.issue_key from issue_external_links link
		where ` + gitHubItemOfLink + ` = any(array(select address from addresses))
	)
	select wanted.repo, wanted.number, coalesce(h.issue_key, ''), h.title, upper(h.head_ref), wanted.own
	from wanted cross join lateral (
		select issue_key, title, head_ref from pull_request_heads where lower(repo) = wanted.name and number = wanted.number offset 0
	) h
	union
	select addresses.repo, addresses.number, links.issue_key, '', '', addresses.own from links join addresses using (address)`
)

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
// repository spellings in pulls. A pull request keeps its number when its repository is renamed, so a row
// under any stored name of the repository speaks of it. One that no row speaks of is not among them. It reads nothing,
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
	for i, pull := range pulls {
		repos[i], numbers[i] = strings.ToLower(pull.Repo), pull.Number
	}
	rows, err := q.Query(ctx, pullRequestIssuesSQL, repos, numbers)
	if err != nil {
		return nil, fmt.Errorf("read the issues of pull requests: %w", err)
	}
	var (
		key                   delivery.PullRequestKey
		holder, title, branch string
		own                   bool
		keys                  []string
		held, named           = map[delivery.PullRequestKey][]string{}, map[delivery.PullRequestKey][]string{}
	)
	if _, err := pgx.ForEachRow(rows, []any{&key.Repo, &key.Number, &holder, &title, &branch, &own}, func() error {
		hides := attributiontext.Keys(title, branch)
		switch {
		case holder == "":
		case own:
			held[key] = append(held[key], holder)
			keys = append(keys, holder)
		default:
			hides = append(hides, holder)
		}
		named[key] = append(named[key], hides...)
		keys = append(keys, hides...)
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
