package githubrest

import (
	"context"
	"net/url"
	"strings"
	"time"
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

// OpenPullRequestOn is the open pull request on branch of the client's repository, whose owner is
// owner (GET /pulls?head=<owner>:<branch>&state=open), and whether there is one. The list's filter
// is not taken on trust: a listed pull request counts only when its head.ref is branch and its head
// lives in its own base repository (HeadInBase), since the filter names an owner, not a repository,
// and GitHub lets an organization fork its own repository, so the list can hold a fork's pull
// request on a branch of the same name. The workflow keeps one pull request per branch and assumes
// one is open at a time, so of two it takes the first GitHub lists.
func (c Client) OpenPullRequestOn(ctx context.Context, owner, branch string) (PullRequest, bool, error) {
	var pulls []PullRequest
	query := url.Values{"head": {owner + ":" + branch}, "state": {"open"}}
	if err := c.Get(ctx, "/pulls?"+query.Encode(), &pulls); err != nil {
		return PullRequest{}, false, err
	}
	for _, pull := range pulls {
		if pull.Head.Ref == branch && pull.HeadInBase() {
			return pull, true, nil
		}
	}
	return PullRequest{}, false, nil
}
