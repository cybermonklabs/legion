package ghbranch

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
)

func DefaultBranch(ctx context.Context, github githubrest.Client, repo ghrepo.Repository) (string, error) {
	info, err := Read(ctx, github, repo)
	if err != nil {
		return "", err
	}
	return info.DefaultBranch, nil
}

type Repository struct {
	Name          ghrepo.Repository
	DefaultBranch string
	ID            uint64
}

type repositoryResponse struct {
	FullName      string `json:"full_name"`
	DefaultBranch string `json:"default_branch"`
	ID            uint64 `json:"id"`
}

func Read(ctx context.Context, github githubrest.Client, repo ghrepo.Repository) (Repository, error) {
	var info repositoryResponse
	if err := github.Get(ctx, "", &info); err != nil {
		return Repository{}, fmt.Errorf("read the default branch of %s: %w", repo, err)
	}
	return info.repository(repo)
}

func ReadConditional(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, etag string, kept Repository) (Repository, string, error) {
	var info repositoryResponse
	next, unchanged, err := github.GetConditional(ctx, "", etag, &info)
	if err != nil {
		return Repository{}, "", fmt.Errorf("read the default branch of %s: %w", repo, err)
	}
	if unchanged {
		return kept, next, nil
	}
	read, err := info.repository(repo)
	return read, next, err
}

func (info repositoryResponse) repository(repo ghrepo.Repository) (Repository, error) {
	if info.DefaultBranch == "" {
		return Repository{}, fmt.Errorf("read the default branch of %s: GitHub named no default branch", repo)
	}
	name, err := ghrepo.Parse("GitHub's full_name of "+repo.String(), info.FullName)
	if err != nil {
		return Repository{}, err
	}
	return Repository{Name: name, DefaultBranch: info.DefaultBranch, ID: info.ID}, nil
}
