package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type armedFailure struct {
	on atomic.Bool
}

func (a *armedFailure) fire() bool {
	return a.on.CompareAndSwap(true, false)
}

type failingIssueRecords struct {
	record.Store
	armed *armedFailure
}

func (s failingIssueRecords) Issue(ctx context.Context, tx pgx.Tx, issue string) (*record.Issue, error) {
	if s.armed.fire() {
		return nil, errors.New("the database closed the connection")
	}
	return s.Store.Issue(ctx, tx, issue)
}

type failingPullRecords struct {
	record.Store
	armed *armedFailure
}

func (s failingPullRecords) PullRequestRowByNumber(ctx context.Context, tx pgx.Tx, repo string, number int) (*record.PullRequest, error) {
	if s.armed.fire() {
		return nil, errors.New("the database closed the connection")
	}
	return s.Store.PullRequestRowByNumber(ctx, tx, repo, number)
}

type failingPullWrites struct {
	record.Store
	armed *armedFailure
}

func (s failingPullWrites) PutPullRequest(ctx context.Context, tx pgx.Tx, pr record.PullRequest) error {
	if s.armed.fire() {
		return errors.New("the database closed the connection")
	}
	return s.Store.PutPullRequest(ctx, tx, pr)
}

type failingTokens struct {
	appauth.Tokens
	armed *armedFailure
}

func (s failingTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	if s.armed.fire() {
		return appauth.Lease{}, mintTimedOut(role, owner)
	}
	return s.Tokens.Token(ctx, role, owner)
}

func mintTimedOut(role appauth.AppRole, owner string) error {
	return &appauth.TransientError{Err: fmt.Errorf("mint the %s token for %s: %w", role, owner, context.DeadlineExceeded)}
}
