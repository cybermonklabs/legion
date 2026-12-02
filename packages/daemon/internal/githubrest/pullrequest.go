package githubrest

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// PullRequest is one pull request as GitHub answers GET /pulls/{number} and lists it in GET
// /pulls: its number, state (open or closed), page, body, base branch and repository, head branch,
// commit and the repository the head lives in (nil when GitHub no longer has it, a deleted fork),
// when it last changed, whether and when it merged and its merge commit, and its nullable, lazily
// computed `mergeable`, which the list leaves out, as it leaves out `merged` (merged_at says it
// there).
type PullRequest struct {
	Number  int    `json:"number"`
	State   string `json:"state"`
	HTMLURL string `json:"html_url"`
	Body    string `json:"body"`
	Base    struct {
		Ref  string `json:"ref"`
		Repo *Repo  `json:"repo"`
	} `json:"base"`
	Head struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *Repo  `json:"repo"`
	} `json:"head"`
	UpdatedAt      time.Time  `json:"updated_at"`
	Mergeable      *bool      `json:"mergeable"`
	Merged         bool       `json:"merged"`
	MergedAt       *time.Time `json:"merged_at"`
	MergeCommitSHA string     `json:"merge_commit_sha"`
}

// Repo is a pull request's base or head repository as GitHub names it in the same answer: its
// owner/name as GitHub holds it now, after any rename or transfer.
type Repo struct {
	FullName string `json:"full_name"`
}

// sameRepo says whether a and b name one repository, compared without case. A nil one, which
// GitHub answers for a deleted fork, is no repository and the same as none.
func sameRepo(a, b *Repo) bool {
	return a != nil && b != nil && a.FullName != "" && strings.EqualFold(a.FullName, b.FullName)
}

// IsMerged says whether GitHub shows the pull request merged: `merged` on GET /pulls/{number}, or
// a `merged_at`, which the list carries too.
func (p PullRequest) IsMerged() bool {
	return p.Merged || p.MergedAt != nil
}

// HeadInBase says whether the pull request's head lives in its own base repository: a branch of
// the repository itself, not of a fork, whose branch may carry any name. It is GitHub's own test
// of a cross-repository pull request, and it reads both repositories from the one answer, so it
// holds however GitHub names the repository now: after a rename or a transfer GitHub names the
// new name for both, and a repository made at the old name is another repository.
func (p PullRequest) HeadInBase() bool {
	return sameRepo(p.Head.Repo, p.Base.Repo)
}

const openPullRequestsByHead = `query OpenPullRequestsByHead($owner: String!, $name: String!, $head: String!, $after: String) {
  repository(owner: $owner, name: $name) {
    pullRequests(headRefName: $head, states: [OPEN], orderBy: {field: CREATED_AT, direction: DESC}, first: 20, after: $after) {
      nodes {
        number
        state
        url
        body
        baseRefName
        baseRepository { nameWithOwner }
        headRefName
        headRefOid
        headRepository { nameWithOwner }
        updatedAt
      }
      pageInfo { hasNextPage endCursor }
    }
  }
}`

// OpenPullRequestOn reads the open pull requests on branch of repository using the client's
// GraphQL endpoint. The head ref must match exactly, and a pull request from a fork into the
// repository does not count (HeadInBase). Of two matches, it takes the newest by creation time,
// as the REST list did.
func (c Client) OpenPullRequestOn(ctx context.Context, repository ghrepo.Repository, branch string) (PullRequest, bool, error) {
	type repoName struct {
		FullName string `json:"nameWithOwner"`
	}
	variables := map[string]any{"owner": repository.Owner(), "name": repository.Name(), "head": branch}
	for cursor := ""; ; {
		var data struct {
			Repository *struct {
				PullRequests *struct {
					Nodes []struct {
						Number         int       `json:"number"`
						State          string    `json:"state"`
						URL            string    `json:"url"`
						Body           string    `json:"body"`
						BaseRefName    string    `json:"baseRefName"`
						BaseRepository *repoName `json:"baseRepository"`
						HeadRefName    string    `json:"headRefName"`
						HeadRefOID     string    `json:"headRefOid"`
						HeadRepository *repoName `json:"headRepository"`
						UpdatedAt      time.Time `json:"updatedAt"`
					} `json:"nodes"`
					PageInfo struct {
						HasNextPage bool   `json:"hasNextPage"`
						EndCursor   string `json:"endCursor"`
					} `json:"pageInfo"`
				} `json:"pullRequests"`
			} `json:"repository"`
		}
		if err := c.GraphQL(ctx, openPullRequestsByHead, variables, &data); err != nil {
			return PullRequest{}, false, err
		}
		if data.Repository == nil || data.Repository.PullRequests == nil {
			return PullRequest{}, false, fmt.Errorf("GitHub did not answer the open pull requests query for %s", repository)
		}
		page := data.Repository.PullRequests
		for i := range page.Nodes {
			node := &page.Nodes[i]
			if node.HeadRefName != branch {
				continue
			}
			var pull PullRequest
			pull.Base.Ref, pull.Base.Repo = node.BaseRefName, (*Repo)(node.BaseRepository)
			pull.Head.Ref, pull.Head.SHA, pull.Head.Repo = node.HeadRefName, node.HeadRefOID, (*Repo)(node.HeadRepository)
			if pull.HeadInBase() {
				pull.Number, pull.State = node.Number, strings.ToLower(node.State)
				pull.HTMLURL, pull.Body, pull.UpdatedAt = node.URL, node.Body, node.UpdatedAt
				return pull, true, nil
			}
		}
		if !page.PageInfo.HasNextPage {
			return PullRequest{}, false, nil
		}
		next := page.PageInfo.EndCursor
		if next == "" || next == cursor {
			return PullRequest{}, false, fmt.Errorf("GitHub did not advance the open pull requests cursor for %s", repository)
		}
		cursor, variables["after"] = next, next
	}
}
