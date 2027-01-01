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
	with names as materialized (select name from public.pull_request_repository_names(array[lower($1)]))
	select number, coalesce(issue_key, ''), title, upper(head_ref), lower(repo) = lower($1) from pull_request_heads
	where number = any($2::integer[]) and lower(repo) = any(array(select name from names))
	union
	select split_part(` + gitHubItemOfLink + `, '/', 4)::integer, link.issue_key, '', '',
		regexp_replace(substring(` + gitHubItemOfLink + ` from '^[^/]+/[^/]+'), '\.git$', '') = lower($1) from issue_external_links link
	where ` + gitHubItemOfLink + ` = any(array(
		select names.name || form.page || asked.number from names cross join unnest($2::integer[]) asked(number)
		cross join (values ('/pull/'), ('/issues/'), ('.git/pull/'), ('.git/issues/')) form(page)))`
)

// PullRequestSights reads the PullRequestSight of numbers in repository, which is owner/name in any
// letter case. A pull request keeps its number when its repository is renamed, so a row under any stored name
// of the repository speaks of it. A number that no row speaks of is not among them. It reads nothing, and answers none,
// for a viewer who sees every project. The search for links gets its addresses from a subselect, so that
// PostgreSQL plans it for a list whose length it does not know: it takes the index of the links where many
// are stored, and reads each link once where few are. Planned for the addresses of 50 numbers, it would
// read every link also where thousands are stored.
func PullRequestSights(ctx context.Context, q store.Queryer, viewer model.Viewer, repository string, numbers []int) (map[int]PullRequestSight, error) {
	if access.SeesEveryRow(viewer) || len(numbers) == 0 {
		return nil, nil
	}
	defer AuthTimeOf(ctx).Span()()
	rows, err := q.Query(ctx, pullRequestIssuesSQL, repository, numbers)
	if err != nil {
		return nil, fmt.Errorf("read the issues of pull requests: %w", err)
	}
	var (
		number                int
		holder, title, branch string
		own                   bool
		keys                  []string
		held, named           = map[int][]string{}, map[int][]string{}
	)
	if _, err := pgx.ForEachRow(rows, []any{&number, &holder, &title, &branch, &own}, func() error {
		hides := attributiontext.Keys(title, branch)
		switch {
		case holder == "":
		case own:
			held[number] = append(held[number], holder)
			keys = append(keys, holder)
		default:
			hides = append(hides, holder)
		}
		named[number] = append(named[number], hides...)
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
