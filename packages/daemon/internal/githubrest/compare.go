package githubrest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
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

// ComparedCommit is one commit of GitHub's compare list, which is ordered oldest first.
type ComparedCommit struct {
	SHA string `json:"sha"`
}

// CommitComparison keeps the whole commit list beside GitHub's count, so a caller can refuse a
// truncated list rather than mistaking it for the whole difference.
type CommitComparison struct {
	Commits []ComparedCommit
	AheadBy int
}

// CompareCommits reads every page of the commits head holds that base lacks, plus ahead_by.
// The first page supplies the count and its commits together; GetListPages follows any remaining
// pages. A caller comparing one snapshot uses commit ids so the refs cannot move between pages.
func (c Client) CompareCommits(ctx context.Context, base, head string) (CommitComparison, error) {
	path := "/compare/" + RefPath(base) + "..." + RefPath(head) + "?per_page=100"
	var first struct {
		Commits json.RawMessage `json:"commits"`
		AheadBy int             `json:"ahead_by"`
	}
	headers, err := c.GetHeaders(ctx, path, &first)
	if err != nil {
		return CommitComparison{}, err
	}
	if first.Commits == nil {
		return CommitComparison{}, fmt.Errorf("GitHub answered GET %s with no %q list", path, "commits")
	}
	comparison := CommitComparison{AheadBy: first.AheadBy}
	if err := json.Unmarshal(first.Commits, &comparison.Commits); err != nil {
		return CommitComparison{}, fmt.Errorf("decode the %q list GitHub answered GET %s with: %w", "commits", path, err)
	}
	if next := nextPage(headers.Get("Link")); next != "" {
		rest, err := GetListPages[ComparedCommit](ctx, c, next, "commits")
		if err != nil {
			return CommitComparison{}, err
		}
		comparison.Commits = append(comparison.Commits, rest...)
	}
	return comparison, nil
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
