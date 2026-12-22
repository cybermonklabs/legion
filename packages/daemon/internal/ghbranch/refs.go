package ghbranch

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
)

var errNoCommit = errors.New("GitHub named no commit")

// refCommit reads the commit a ref names. A 404 for the ref means it does not exist;
// any other failed read returns GitHub's error.
func refCommit(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, branch string) (string, bool, error) {
	var read struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	err := github.Get(ctx, "/git/ref/heads/"+githubrest.RefPath(branch), &read)
	var answer *githubrest.Answer
	if errors.As(err, &answer) && answer.Status == http.StatusNotFound && !answer.RateLimited {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read refs/heads/%s of %s: %w", branch, repo, err)
	}
	if read.Object.SHA == "" {
		return "", false, fmt.Errorf("read refs/heads/%s of %s: %w", branch, repo, errNoCommit)
	}
	return read.Object.SHA, true, nil
}

// Holds reports whether tip includes head. One commit per page keeps the answer small;
// the status still describes the whole comparison.
func Holds(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, tip, head string) (bool, error) {
	var compared struct {
		Status string `json:"status"`
	}
	if err := github.Get(ctx, "/compare/"+head+"..."+tip+"?per_page=1", &compared); err != nil {
		return false, fmt.Errorf("compare %s with %s on %s: %w", tip, head, repo, err)
	}
	switch compared.Status {
	case "ahead", "identical":
		return true, nil
	case "behind", "diverged":
		return false, nil
	}
	return false, fmt.Errorf("compare %s with %s on %s: GitHub answered the status %q", tip, head, repo, compared.Status)
}
