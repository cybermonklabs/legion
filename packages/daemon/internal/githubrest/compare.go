package githubrest

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// Comparison is GitHub's compare of two commits (GET /compare/{base}...{head}): its status, one of
// ahead, behind, identical or diverged, and AheadBy, how many commits head holds that base lacks.
// A head that holds such a commit has AheadBy above 0 whatever its status: ahead, or diverged once
// base moved on past where head left it.
type Comparison struct {
	Status  string `json:"status"`
	AheadBy int    `json:"ahead_by"`
}

// Compare is GitHub's compare of base and head of the client's repository, each a branch or a
// commit, a branch's slashes kept as GitHub reads a branch name on its REST routes. It asks for one
// commit of the list, since a reader of the counts reads no commit of it. An answer other than 2xx
// is an *Answer, a 404 for a base or head GitHub lacks among them.
func (c Client) Compare(ctx context.Context, base, head string) (Comparison, error) {
	var comparison Comparison
	err := c.Get(ctx, "/compare/"+RefPath(base)+"..."+RefPath(head)+"?per_page=1", &comparison)
	return comparison, err
}

// AnyComparedCommit reads the commits in base..head, stopping at the first
// message match. Callers pin both revisions before reading pages.
func (c Client) AnyComparedCommit(ctx context.Context, base, head string, match func(sha, message string) (bool, error)) (bool, error) {
	const perPage = 100
	path := "/compare/" + RefPath(base) + "..." + RefPath(head) + "?per_page=100&page="
	read, total := 0, 0
	for page := 1; ; page++ {
		var result struct {
			Total   *int `json:"total_commits"`
			Commits []struct {
				SHA    string `json:"sha"`
				Commit struct {
					Message *string `json:"message"`
				} `json:"commit"`
			} `json:"commits"`
		}
		if err := c.Get(ctx, path+strconv.Itoa(page), &result); err != nil {
			return false, err
		}
		if page == 1 && result.Total != nil {
			total = *result.Total
		}
		if result.Total == nil || *result.Total != total || total < read || len(result.Commits) != min(perPage, total-read) {
			return false, fmt.Errorf("incomplete comparison of %s and %s on page %d", base, head, page)
		}
		for _, commit := range result.Commits {
			if commit.SHA == "" || commit.Commit.Message == nil {
				return false, fmt.Errorf("comparison of %s and %s has a commit without its SHA or message", base, head)
			}
			if matched, err := match(commit.SHA, *commit.Commit.Message); matched || err != nil {
				return matched, err
			}
		}
		read += len(result.Commits)
		if read == total {
			return false, nil
		}
	}
}

// RefPath is branch as a path under any route of GitHub's REST API that takes a branch name with
// its slashes kept - /git/ref/heads/, /rules/branches/, /branches/, and each side of a compare's
// /compare/{base}...{head}, which takes a commit as well: every character a URL path would read
// as its own syntax (`#`, `?`, `%`, and the rest url.PathEscape escapes) escaped, and each `/`
// kept, since GitHub reads a branch name's slashes as part of the name on each of those routes, so
// GitHub reads the one branch named. A `%2F` written in the name stays itself: its `%` is escaped
// with the rest, so no slash comes of it.
func RefPath(branch string) string {
	return strings.ReplaceAll(url.PathEscape(branch), "%2F", "/")
}
