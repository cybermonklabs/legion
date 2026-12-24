package daemon

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (w *workflowRuntime) keptFactsConfig(cfg *workflow.Config) {
	cfg.ResolveReview = w.resolveKeptReview
}

func (w *workflowRuntime) resolveKeptReview(ctx context.Context, review intake.PullRequestReview) (intake.PullRequestReview, error) {
	resolved, err := intake.ResolveAuthorCanWrite(ctx, review, w.reviewerCanWrite)
	var answer *githubrest.Answer
	if errors.As(err, &answer) && (answer.Status == http.StatusNotFound || answer.Status == http.StatusGone) {
		return resolved, &intake.ReviewGone{Status: answer.Status, Err: err}
	}
	return resolved, err
}

var errNoStreamPoint = errors.New("no intake consumers to read the notification stream's position from")

func (w *workflowRuntime) streamAt(ctx context.Context) (intake.StreamPoint, error) {
	if w.consumers != nil {
		return w.consumers.StreamPoint(ctx)
	}
	return streamPointWithoutConsumers(ctx)
}

var streamPointForTests func(ctx context.Context) (intake.StreamPoint, error)

func streamPointWithoutConsumers(ctx context.Context) (intake.StreamPoint, error) {
	if streamPointForTests != nil {
		return streamPointForTests(ctx)
	}
	return intake.StreamPoint{}, errNoStreamPoint
}
