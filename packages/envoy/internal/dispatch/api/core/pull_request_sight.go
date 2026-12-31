package core

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PullRequestSight is what the stored rows say to one viewer of a pull request or an issue of GitHub's.
type PullRequestSight struct {
	// Hidden is set where an issue that the viewer does not see holds it, by the stored head or the
	// delivery row, links it, by an address that can go on after the number, or is named in its title
	// or its branch. An issue that the viewer sees takes nothing from that: a link of its own moves the
	// stored issue, and the title stays.
	Hidden bool
	// Held is set where an issue that the viewer sees holds it or links it.
	Held bool
}

var pullRequestIssuesSQL = `
	with asked as (
		select number, 'https://github.com/' || lower($1::text) as repository_url from unnest($2::integer[]) as given(number)
	)
	select number, coalesce(issue_key, ''), title, upper(head_ref) from pull_request_heads
	where number = any($2::integer[]) and lower(repo) = lower($1)
	union
	select number, coalesce(issue_key, ''), title, coalesce(array_to_string(attribution_branch_keys, ' '), '') from delivery_pull_requests
	where number = any($2::integer[]) and lower(repo) = lower($1)
	union
	select asked.number, link.issue_key, '', '' from asked
	join issue_external_links link
		on lower(link.url) = any(array[repository_url || '/pull/' || asked.number, repository_url || '/issues/' || asked.number])
	union
	-- The index finds the bare address alone, so the links of a project that the viewer does not see are read whole.
	select asked.number, link.issue_key, '', '' from projects
	join issues on issues.project_key = projects.key
	join issue_external_links link on link.issue_key = issues.key
	cross join lateral string_to_array(lower(link.url), '/') as address
	join asked on asked.number::text = substring(address[7] from '^[0-9]+')
	where not ` + access.ProjectClause("projects.key", "$3") + `
		and address[3] in ('github.com', 'www.github.com') and address[4] || '/' || address[5] = lower($1) and address[6] in ('pull', 'issues')`

// PullRequestSights reads the PullRequestSight of numbers in repository, which is owner/name in any
// letter case. A number that no row speaks of is not among them. It reads nothing, and answers none,
// for a viewer who sees every project.
func PullRequestSights(ctx context.Context, q store.Queryer, viewer model.Viewer, repository string, numbers []int) (map[int]PullRequestSight, error) {
	if access.SeesEveryRow(viewer) || len(numbers) == 0 {
		return nil, nil
	}
	defer AuthTimeOf(ctx).Span()()
	rows, err := q.Query(ctx, pullRequestIssuesSQL, repository, numbers, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read the issues of pull requests: %w", err)
	}
	var (
		number                int
		holder, title, branch string
		keys                  []string
		held, named           = map[int][]string{}, map[int][]string{}
	)
	if _, err := pgx.ForEachRow(rows, []any{&number, &holder, &title, &branch}, func() error {
		if holder != "" {
			held[number] = append(held[number], holder)
			keys = append(keys, holder)
		}
		texts := attributiontext.Keys(title, branch)
		named[number] = append(named[number], texts...)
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
	sights := make(map[int]PullRequestSight, len(named))
	for number := range named {
		var sight PullRequestSight
		for _, key := range held[number] {
			sight.Hidden, sight.Held = sight.Hidden || !seen[key], sight.Held || seen[key]
		}
		for _, key := range named[number] {
			sight.Hidden = sight.Hidden || !seen[key]
		}
		sights[number] = sight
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
