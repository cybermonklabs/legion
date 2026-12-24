package ghbranch

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
)

func Head(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, branch string) (string, error) {
	commit, found, err := refCommit(ctx, github, repo, branch)
	if err == nil && !found {
		err = fmt.Errorf("read refs/heads/%s of %s: %w", branch, repo, errNoRef)
	}
	return commit, err
}

var errNoRef = fmt.Errorf("%w", errNoCommit)

func NoBranch(err error) bool {
	return errors.Is(err, errNoRef)
}
