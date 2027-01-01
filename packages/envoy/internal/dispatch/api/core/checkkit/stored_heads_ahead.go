package checkkit

import (
	"context"
	"log/slog"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// storedHeadsAhead holds the stored heads that Learn read of every result's commit in one statement,
// where readsAhead asks for that. A read of GitHub can store or lay the heads of a later commit, so
// each one forgets them.
type storedHeadsAhead struct {
	readsAhead  bool
	storedHeads map[[3]string]delivery.StoredHeads
}

// readStoredHeads follows readAnsweredElsewhere: another process stores the heads of a commit before
// it records that the commit is answered.
func (c *ComparisonReader) readStoredHeads(ctx context.Context, checks []displaymodel.CheckBlock) {
	if !c.readsAhead {
		return
	}
	asked := map[[3]string]struct{}{}
	for _, check := range checks {
		if check.When != docs.CheckWhenBeforeMerge {
			continue
		}
		for _, result := range check.Results {
			if repo, read := c.readThroughRepository(ctx, result); read == delivery.RepositoryReadable {
				asked[[3]string{repo, result.CommitSHA, result.CheckIssueKey}] = struct{}{}
			}
		}
	}
	if len(asked) == 0 {
		return
	}
	stored, err := delivery.HeadsStoredAt(ctx, c.server.Deps.Store.Pool, slices.Collect(maps.Keys(asked)), c.Answers)
	if err != nil {
		slog.Warn("dispatch: read the stored pull request heads of the results' commits", apirefusal.LogFields(err)...)
		return
	}
	c.storedHeads = stored
}

func (c *ComparisonReader) headsStoredAt(ctx context.Context, repo, sha, issueKey string) (stored, unattributed bool, err error) {
	if heads, ahead := c.storedHeads[[3]string{repo, sha, issueKey}]; ahead {
		return heads.Stored, heads.Unattributed, nil
	}
	return delivery.HeadStoredAt(c.server.Hooks.BeforeStoredHeadsRead(ctx, repo, sha), c.server.Deps.Store.Pool, repo, sha, issueKey, c.Answers)
}

func (c *ComparisonReader) headStoredAt(ctx context.Context, repo, sha, issueKey string) (stored, unattributed bool, err error) {
	stored, unattributed, err = c.headsStoredAt(ctx, repo, sha, issueKey)
	if err != nil {
		slog.Warn("dispatch: read the stored pull request heads of a commit",
			append([]any{"repo", repo, "commit", sha}, apirefusal.LogFields(err)...)...)
	}
	return stored, unattributed, err
}
