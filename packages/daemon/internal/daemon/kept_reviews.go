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
// does not record yet (intake's kept.go): a kept review is resolved by the readers a recorded pull
// request's review is resolved by (resolveKeptReview), before the transaction that records the pull
// request applies it.
func (w *workflowRuntime) keptFactsConfig(cfg *workflow.Config) {
	cfg.ResolveReview = w.resolveKeptReview
}

// resolveKeptReview is the engine's Config.ResolveReview: a kept review with its body restored
// (reviewBody) and its author's write access read (reviewerCanWrite), as the consumer reads a
// recorded pull request's review (intake.ConsumerSpec.ReviewBody, ReviewPermission). The pull
// request is not recorded yet when these reads run, which both readers otherwise take as nothing to
// read; intake marks the context (intake.ResolvingKeptReview), and reviewedRepository reads it. A
// read GitHub answered 404 or 410 says the review is gone (intake.ReviewGone), which the recording
// gives up; reviewerCanWrite answers a 404 for the permission as no write access, so only its 410
// reaches here.
func (w *workflowRuntime) resolveKeptReview(ctx context.Context, review intake.PullRequestReview) (intake.PullRequestReview, error) {
	resolved, err := intake.ResolveReview(ctx, review, w.reviewBody, w.reviewerCanWrite)
	var answer *githubrest.Answer
	if errors.As(err, &answer) && (answer.Status == http.StatusNotFound || answer.Status == http.StatusGone) {
		return resolved, &intake.ReviewGone{Status: answer.Status, Err: err}
	}
	return resolved, err
}

// errNoStreamPoint is the failure of a read of GitHub that can record a pull request in a runtime
// with no intake consumers to read the stream's position from.
var errNoStreamPoint = errors.New("no intake consumers to read the notification stream's position from")

// streamAt is the notification stream's position just before a read of GitHub that can record a
// pull request (intake.Consumers.StreamPoint): the point at which that read records it, so the facts
// intake kept for it apply in stream order. A position that cannot be read fails the read, which its
// caller makes again on its own schedule, rather than recording at no known point. streamPoint, where
// a test set it, answers in place of the consumers.
func (w *workflowRuntime) streamAt(ctx context.Context) (intake.StreamPoint, error) {
	if w.streamPoint != nil {
		return w.streamPoint(ctx)
	}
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
