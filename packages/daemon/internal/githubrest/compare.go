package githubrest

import (
	"context"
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

type ComparedCommit struct {
	SHA     string `json:"sha"`
	Parents []struct {
		SHA string `json:"sha"`
	} `json:"parents"`
	Commit struct {
		Message string `json:"message"`
	} `json:"commit"`
}

// CompareCommits reports whether the commit list is complete. GitHub caps an unpaginated comparison at 250 commits.
func (c Client) CompareCommits(ctx context.Context, base, head string) ([]ComparedCommit, bool, error) {
	var compared struct {
		Comparison
		Total   int              `json:"total_commits"`
		Commits []ComparedCommit `json:"commits"`
	}
	err := c.Get(ctx, "/compare/"+RefPath(base)+"..."+RefPath(head), &compared)
	if err != nil {
		return nil, false, err
	}
	switch compared.Status {
	case "ahead", "diverged":
		if compared.AheadBy <= 0 {
			return nil, false, nil
		}
	case "behind", "identical":
		if compared.AheadBy != 0 {
			return nil, false, nil
		}
	default:
		return nil, false, nil
	}
	if compared.Total != compared.AheadBy || len(compared.Commits) != compared.AheadBy {
		return nil, false, nil
	}
	return compared.Commits, true, nil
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
