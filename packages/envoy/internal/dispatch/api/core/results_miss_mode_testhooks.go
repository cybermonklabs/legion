//go:build testhooks

package core

import (
	"context"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var resultsMissMode = os.Getenv("DISPATCH_TEST_RESULTS_MISS_MODE")

func resultsMissPermit(permit func(context.Context) error) func(context.Context) error {
	if resultsMissMode == "no_share" {
		return func(context.Context) error { return nil }
	}
	return permit
}

func (c *ComparisonReader) resultsHoldOverride(ctx context.Context, repo, commit, merge string, key causeKey) (heldAnswer[delivery.HoldAnswer], bool) {
	if resultsMissMode != "every_get" {
		return heldAnswer[delivery.HoldAnswer]{}, false
	}
	return c.forceResultsHold(ctx, repo, commit, merge, key), true
}

func (c *ComparisonReader) forceResultsHold(ctx context.Context, repo, commit, merge string, key causeKey) heldAnswer[delivery.HoldAnswer] {
	failed := func(err error) heldAnswer[delivery.HoldAnswer] {
		return heldAnswer[delivery.HoldAnswer]{answer: delivery.HoldUnknown, cause: c.holdsMissCause(key, err)}
	}
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return failed(err)
	}
	call, done := delivery.GitHubCall(ctx)
	github := c.server.Deps.ResultsGitHubForAPI()
	token, err := github.RepositoryToken(call, owner, name)
	if err != nil {
		return failed(done(err))
	}
	holds, err := github.CommitOnBranch(call, token, owner, name, commit, merge)
	if err := done(err); err != nil {
		return failed(err)
	}
	if holds {
		return heldAnswer[delivery.HoldAnswer]{answer: delivery.Holds}
	}
	return heldAnswer[delivery.HoldAnswer]{answer: delivery.DoesNotHold}
}
