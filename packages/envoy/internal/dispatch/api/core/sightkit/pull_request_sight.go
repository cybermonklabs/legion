package sightkit

import (
	"context"
	"fmt"
	"slices"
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
// it or links it. A link to a comment, a review or the files of it is one too.
type PullRequestSight struct {
	Hidden bool
	Held   bool
}

const (
	gitHubItemOfLink = `substring(lower(link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$')`

	pullRequestIssuesSQL = `
	with wanted as (select * from unnest($1::text[], $2::integer[]) as ref(repo, number))
	select wanted.repo || '/pull/' || h.number, coalesce(h.issue_key, ''), h.title, upper(h.head_ref)
	from wanted join pull_request_heads h on lower(h.repo) = wanted.repo and h.number = wanted.number
	union
	select ` + gitHubItemOfLink + `, link.issue_key, '', '' from issue_external_links link
	where ` + gitHubItemOfLink + ` = any((select $3::text[])::text[])`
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
	addresses := make([]string, 0, 4*len(pulls))
	canonical := make(map[string]delivery.PullRequestKey, 4*len(pulls))
	for i, pull := range pulls {
		repos[i], numbers[i] = strings.ToLower(pull.Repo), pull.Number
		for _, form := range []string{"/pull/", "/issues/", ".git/pull/", ".git/issues/"} {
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
		address, holder, title, branch string
		keys                           []string
		held, named                    = map[delivery.PullRequestKey][]string{}, map[delivery.PullRequestKey][]string{}
	)
	if _, err := pgx.ForEachRow(rows, []any{&address, &holder, &title, &branch}, func() error {
		key := canonical[address]
		if holder != "" {
			held[key] = append(held[key], holder)
			keys = append(keys, holder)
		}
		texts := attributiontext.Keys(title, branch)
		named[key] = append(named[key], texts...)
		keys = append(keys, texts...)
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

// TextsNamingHiddenIssues reads which of texts give the key of an issue that viewer does not see, in capitals or in small
// letters, and answers it of one of them. It reads nothing for a viewer who sees every project.
func TextsNamingHiddenIssues(ctx context.Context, q store.Queryer, viewer model.Viewer, texts []string) (func(text string) bool, error) {
	named := func(texts ...string) []string {
		return attributiontext.Keys(strings.ToUpper(strings.Join(texts, "\n")))
	}
	keys := named(texts...)
	if access.SeesEveryRow(viewer) || len(keys) == 0 {
		return func(string) bool { return false }, nil
	}
	defer AuthTimeOf(ctx).Span()()
	seen, err := seenIssueKeysOf(ctx, q, viewer, keys)
	return func(text string) bool {
		return slices.ContainsFunc(named(text), func(key string) bool { return !slices.Contains(seen, key) })
	}, err
}

// PullRequestsSeen is rows without each one whose pull request, which keyOf names, is Hidden from viewer.
func PullRequestsSeen[Row any](ctx context.Context, q store.Queryer, viewer model.Viewer, rows []Row, keyOf func(Row) delivery.PullRequestKey) ([]Row, error) {
	pulls := make([]delivery.PullRequestKey, len(rows))
	for i, row := range rows {
		pulls[i] = keyOf(row)
	}
	sights, err := PullRequestSights(ctx, q, viewer, pulls)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(rows, func(row Row) bool { return sights[keyOf(row)].Hidden }), nil
}
