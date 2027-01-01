package core

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/attributiontext"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// PullRequestSight is what the stored rows say to one viewer of a pull request or an issue of GitHub's.
// It is Hidden where an issue that the viewer does not see holds it, by the stored head or the delivery
// row, links it, or is named in its title or its branch. An issue that the viewer sees takes nothing
// from that: a link of its own moves the stored issue, and the title stays. It is Held where an issue
// that the viewer sees holds it or links it. A link to a comment, a review or the files of it is one too.
type PullRequestSight struct {
	Hidden bool
	Held   bool
}

const (
	gitHubItemOfLink = `substring(lower(link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$')`

	pullRequestIssuesSQL = `
	select number, coalesce(issue_key, ''), title, upper(head_ref) from pull_request_heads
	where number = any($2::integer[]) and lower(repo) = lower($1)
	union
	select number, coalesce(issue_key, ''), title, coalesce(array_to_string(attribution_branch_keys, ' '), '') from delivery_pull_requests
	where number = any($2::integer[]) and lower(repo) = lower($1)
	union
	select split_part(` + gitHubItemOfLink + `, '/', 4)::integer, link.issue_key, '', '' from issue_external_links link
	where ` + gitHubItemOfLink + ` = any((select $3::text[])::text[])`
)

// PullRequestSights reads the PullRequestSight of numbers in repository, which is owner/name in any
// letter case. A number that no row speaks of is not among them. It reads nothing, and answers none,
// for a viewer who sees every project. The search for links gets its addresses from a subselect, so that
// PostgreSQL plans it for a list whose length it does not know: it takes the index of the links where many
// are stored, and reads each link once where few are. Planned for the addresses of 50 numbers, it would
// read every link also where thousands are stored.
func PullRequestSights(ctx context.Context, q store.Queryer, viewer model.Viewer, repository string, numbers []int) (map[int]PullRequestSight, error) {
	if access.SeesEveryRow(viewer) || len(numbers) == 0 {
		return nil, nil
	}
	defer AuthTimeOf(ctx).Span()()
	addresses := make([]string, 0, 4*len(numbers))
	for _, number := range numbers {
		for _, form := range []string{"/pull/", "/issues/", ".git/pull/", ".git/issues/"} {
			addresses = append(addresses, fmt.Sprintf("%s%s%d", strings.ToLower(repository), form, number))
		}
	}
	rows, err := q.Query(ctx, pullRequestIssuesSQL, repository, numbers, addresses)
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

func issuesNamedBy(pr delivery.DeliveryPullRequest) []string {
	keys := attributiontext.Keys(pr.Title)
	if pr.IssueKey != nil {
		keys = append(keys, *pr.IssueKey)
	}
	if pr.Attribution != nil {
		keys = append(keys, pr.Attribution.BranchKeys...)
	}
	return keys
}

func issuesOfBranch(run delivery.DeliveryRun) []string {
	if run.HeadBranch == nil {
		return nil
	}
	return attributiontext.Keys(strings.ToUpper(*run.HeadBranch))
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
