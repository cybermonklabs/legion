package githubapp

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var ErrNoPullRequestsWrite = errors.New("the installation lacks pull_requests: write")

type PullRequestsGrantError struct {
	InstallationID int64
}

func (e *PullRequestsGrantError) Error() string {
	return fmt.Sprintf("installation %d lacks pull_requests: write", e.InstallationID)
}

func (e *PullRequestsGrantError) Unwrap() error { return ErrNoPullRequestsWrite }

func (c *Client) RepositoryPullRequestsToken(ctx context.Context, owner, repo string) (string, time.Time, error) {
	return c.repositoryScopedToken(ctx, owner, repo, "pull_requests", "write", func(id int64) error {
		return &PullRequestsGrantError{InstallationID: id}
	})
}
