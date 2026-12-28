package ghbranch

import (
	"context"
	"errors"
	"fmt"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubrest"
)

// Head reads the commit a branch names. NoBranch identifies a missing branch; a ref without a
// commit and other GitHub failures are errors of their own.
func Head(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, branch string) (string, error) {
	commit, found, err := refCommit(ctx, github, repo, branch)
	if err == nil && !found {
		err = fmt.Errorf("read refs/heads/%s of %s: %w", branch, repo, errNoRef)
	}
	return commit, err
}

var errNoRef = fmt.Errorf("%w", errNoCommit)

// NoBranch says whether err is Head's answer for a branch GitHub does not have.
func NoBranch(err error) bool {
	return errors.Is(err, errNoRef)
}
