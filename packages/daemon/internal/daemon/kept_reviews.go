package daemon

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// keptFactsConfig wires the engine's part of the facts intake keeps for a pull request the daemon
// does not record yet (intake's kept.go): a kept merge, review and checks settlement are read back
// from GitHub as a recorded pull request's are (resolveKeptMerge, resolveKeptReview,
// resolveKeptChecks), before the transaction that records the pull request applies them.
func (w *workflowRuntime) keptFactsConfig(cfg *workflow.Config) {
	cfg.ResolveMerge = w.resolveKeptMerge
	cfg.ResolveReview = w.resolveKeptReview
	cfg.ResolveChecks = w.resolveKeptChecks
}

// resolveKeptMerge is the engine's Config.ResolveMerge: a kept merge as GitHub answers its pull
// request (intake.ReadMergeBack, by githubReadBack's PullRequest), as the consumer reads a recorded
// pull request's merge.
func (w *workflowRuntime) resolveKeptMerge(ctx context.Context, merged intake.PullRequestMerged) (intake.GitHubAnswer[intake.PullRequestMerged], error) {
	return intake.ReadMergeBack(ctx, w.githubReadBack().PullRequest, merged)
}

// resolveKeptReview is the engine's Config.ResolveReview: a kept review as GitHub answers it
// (githubReadBack's Review) with its author's write access then read (reviewerCanWrite), as the
// consumer reads a recorded pull request's review (intake.ResolveReview). The pull request is not
// recorded yet when these reads run, which reviewerCanWrite otherwise takes as nothing to read;
// intake marks the context (intake.ResolvingKeptReview), and reviewedRepository reads it. A review
// GitHub no longer holds applies nothing (intake.ReadReviewBack). A permission read GitHub answered
// 404 or 410 says the review is gone (intake.ReviewGone), which the recording gives up;
// reviewerCanWrite answers a 404 for the permission as no write access, so only its 410 reaches
// here.
func (w *workflowRuntime) resolveKeptReview(ctx context.Context, review intake.PullRequestReview) (intake.GitHubAnswer[intake.PullRequestReview], error) {
	resolved, err := intake.ResolveReview(ctx, review, w.githubReadBack().Review, w.reviewerCanWrite)
	var answer *githubrest.Answer
	if errors.As(err, &answer) && (answer.Status == http.StatusNotFound || answer.Status == http.StatusGone) {
		return resolved, &intake.ReviewGone{Status: answer.Status, Err: err}
	}
	return resolved, err
}

// resolveKeptChecks is the engine's Config.ResolveChecks: a kept checks settlement as GitHub
// answers its commit's checks (intake.ReadChecksBack, by githubReadBack's Checks), as the consumer
// reads a recorded pull request's settlement.
func (w *workflowRuntime) resolveKeptChecks(ctx context.Context, checks intake.PullRequestChecks) (intake.GitHubAnswer[intake.PullRequestChecks], error) {
	return intake.ReadChecksBack(ctx, w.githubReadBack().Checks, checks)
}

// errNoStreamPoint is the failure of a read of GitHub that can record a pull request in a runtime
// with no intake consumers to read the stream's position from.
var errNoStreamPoint = errors.New("no intake consumers to read the notification stream's position from")

// streamAt is the notification stream's position just before a read of GitHub that can record a
// pull request (intake.Consumers.StreamPoint): the point at which that read records it, so the facts
// intake kept for it apply in stream order. A position that cannot be read fails the read, which its
// caller makes again on its own schedule, rather than recording at no known point.
func (w *workflowRuntime) streamAt(ctx context.Context) (intake.StreamPoint, error) {
	if w.consumers != nil {
		return w.consumers.StreamPoint(ctx)
	}
	return streamPointWithoutConsumers(ctx)
}

// streamPointForTests, which this package's tests set once (a _test.go file's init), answers the
// stream's position for a runtime or an outbox a test builds by hand with no intake consumers and no
// reader of its own; nil in production, where such a read fails (errNoStreamPoint).
var streamPointForTests func(ctx context.Context) (intake.StreamPoint, error)

// streamPointWithoutConsumers is streamPointForTests where a test set it, and errNoStreamPoint
// otherwise.
func streamPointWithoutConsumers(ctx context.Context) (intake.StreamPoint, error) {
	if streamPointForTests != nil {
		return streamPointForTests(ctx)
	}
	return intake.StreamPoint{}, errNoStreamPoint
}
