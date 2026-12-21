package githubrest

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"time"
)

// PullRequest is one pull request as GitHub answers GET /pulls/{number} and lists it in GET
// /pulls: its number, state (open or closed), whether it is a draft, page, body, base branch and
// repository, head branch, commit and the repository the head lives in (nil when GitHub no longer
// has it, a deleted fork), when it last changed, when it closed (closed_at, nil while it is open; a
// merge closes it too), whether and when it merged and its merge commit, and its nullable, lazily
// computed `mergeable`, which the list leaves out, as it leaves out `merged` (merged_at says it
// there).
type PullRequest struct {
	Number  int    `json:"number"`
	State   string `json:"state"`
	Draft   bool   `json:"draft"`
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
	ClosedAt       *time.Time `json:"closed_at"`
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

// BaseRepository is the repository the pull request merges into, as GitHub names it now
// (base.repo.full_name): the pull request's own repository, under the name GitHub holds it under,
// whatever name the request that read it asked under, since GitHub answers a request made under a
// repository's earlier name with the repository it renamed it to. "" where the answer names none.
func (p PullRequest) BaseRepository() string {
	return p.Base.Repo.fullName()
}

// HeadRepository is the repository the pull request's head branch lives in, as GitHub names it
// now (head.repo.full_name): BaseRepository for a branch of the repository itself, another for a
// fork's, and "" where the answer names none, which GitHub answers once it no longer has a fork.
func (p PullRequest) HeadRepository() string {
	return p.Head.Repo.fullName()
}

// fullName is the repository's owner/name, "" for none.
func (r *Repo) fullName() string {
	if r == nil {
		return ""
	}
	return r.FullName
}

// OpenPullRequestsOn is each open pull request on branch of the client's repository, whose owner
// is owner (GET /pulls?head=<owner>:<branch>&state=open), in the order GitHub lists them, newest
// first. A branch can hold several, each onto a base of its own (D1 of dispatch://INFRA-5910), so
// a read that has only a branch takes each of them and chooses among them by its own rule. The
// list's filter is not taken on trust: a listed pull request counts only when its head.ref is
// branch and its head lives in its own base repository (HeadInBase), since the filter names an
// owner, not a repository, and GitHub lets an organization fork its own repository, so the list
// can hold a fork's pull request on a branch of the same name. It reads every page GitHub answers
// (GetPages), and filters them all as one list.
func (c Client) OpenPullRequestsOn(ctx context.Context, owner, branch string) ([]PullRequest, error) {
	return c.pullRequestsOn(ctx, owner, branch, "open")
}

// PullRequestsOn includes closed pull requests, so a recycled ref can retire their numbers.
func (c Client) PullRequestsOn(ctx context.Context, owner, branch string) ([]PullRequest, error) {
	return c.pullRequestsOn(ctx, owner, branch, "all")
}

func (c Client) pullRequestsOn(ctx context.Context, owner, branch, state string) ([]PullRequest, error) {
	query := url.Values{"head": {owner + ":" + branch}, "state": {state}}
	listed, err := GetPages[PullRequest](ctx, c, "/pulls?"+query.Encode())
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(listed, func(pull PullRequest) bool {
		return pull.Head.Ref != branch || !pull.HeadInBase()
	}), nil
}
