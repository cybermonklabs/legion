// Package ghbranch reads repository and branch facts from GitHub.
package ghbranch

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
)

// DefaultBranch is repo's default branch as GitHub names it (Read's DefaultBranch).
func DefaultBranch(ctx context.Context, github githubrest.Client, repo ghrepo.Repository) (string, error) {
	info, err := Read(ctx, github, repo)
	if err != nil {
		return "", err
	}
	return info.DefaultBranch, nil
}

// Repository is a repository as GitHub names it: its own spelling of owner and name, which its
// events and the subjects Envoy publishes them on carry, and its default branch.
type Repository struct {
	Name          ghrepo.Repository
	DefaultBranch string
}

// Read is repo as GitHub names it (`full_name` and `default_branch` of `GET /repos/{owner}/{repo}`),
// read through github, the repository's REST API. An answer naming no default branch, or a
// full_name that is not owner/name, is refused by name, as is every answer other than 2xx, whose
// refusal wraps GitHub's *githubrest.Answer so a caller can tell GitHub's rate limit (RateLimited,
// with how long GitHub asks it to wait) from GitHub's verdict on the repository.
func Read(ctx context.Context, github githubrest.Client, repo ghrepo.Repository) (Repository, error) {
	var info struct {
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
	}
	if err := github.Get(ctx, "", &info); err != nil {
		return Repository{}, fmt.Errorf("read the default branch of %s: %w", repo, err)
	}
	if info.DefaultBranch == "" {
		return Repository{}, fmt.Errorf("read the default branch of %s: GitHub named no default branch", repo)
	}
	name, err := ghrepo.Parse("GitHub's full_name of "+repo.String(), info.FullName)
	if err != nil {
		return Repository{}, err
	}
	return Repository{Name: name, DefaultBranch: info.DefaultBranch}, nil
}
