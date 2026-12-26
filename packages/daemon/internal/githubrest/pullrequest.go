package githubrest

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"time"
)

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
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	ClosedAt       *time.Time `json:"closed_at"`
	Mergeable      *bool      `json:"mergeable"`
	Merged         bool       `json:"merged"`
	MergedAt       *time.Time `json:"merged_at"`
	MergeCommitSHA string     `json:"merge_commit_sha"`
}

type Repo struct {
	FullName string `json:"full_name"`
	ID       int64  `json:"id,omitempty"`
}

func sameRepo(a, b *Repo) bool {
	return a != nil && b != nil && a.FullName != "" && strings.EqualFold(a.FullName, b.FullName)
}

func (p PullRequest) IsMerged() bool {
	return p.Merged || p.MergedAt != nil
}

func (p PullRequest) HeadInBase() bool {
	return sameRepo(p.Head.Repo, p.Base.Repo)
}

func (p PullRequest) BaseRepository() string {
	return p.Base.Repo.fullName()
}

func (p PullRequest) HeadRepository() string {
	return p.Head.Repo.fullName()
}

func (r *Repo) fullName() string {
	if r == nil {
		return ""
	}
	return r.FullName
}

func (r *Repo) RepositoryID() int64 {
	if r == nil {
		return 0
	}
	return max(r.ID, 0)
}

func (c Client) OpenPullRequestsOn(ctx context.Context, owner, branch string) ([]PullRequest, error) {
	listed, err := c.PullRequestCandidatesOn(ctx, owner, branch, "open")
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(listed, func(pull PullRequest) bool {
		return pull.Head.Ref != branch || !pull.HeadInBase()
	}), nil
}

func (c Client) PullRequestCandidatesOn(ctx context.Context, owner, branch, state string) ([]PullRequest, error) {
	query := url.Values{"head": {owner + ":" + branch}, "state": {state}}
	return GetPages[PullRequest](ctx, c, "/pulls?"+query.Encode())
}
