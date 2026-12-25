package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (w *workflowRuntime) keptFactsConfig(cfg *workflow.Config) {
	cfg.ResolveReview = w.resolveKeptReview
	cfg.HeadContains = w.headContains
}

func (w *workflowRuntime) headContains(ctx context.Context, repository, head string, inputs map[string]string) (bool, error) {
	recorded, err := ghrepo.Parse("the repository of a task's pull request", repository)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, err := implementClient(ctx, w.tokens, w.githubAPI, w.repositories.serving(recorded))
	if err != nil {
		return false, err
	}
	for id, source := range inputs {
		if source == head {
			continue
		}
		compared, err := github.Compare(ctx, source, head)
		if err != nil {
			return false, fmt.Errorf("compare input %s at %s with the pull request head %s: %w", id, source, head, err)
		}
		switch compared.Status {
		case "ahead", "identical":
		case "behind", "diverged":
			return false, nil
		default:
			return false, fmt.Errorf("compare input %s at %s with the pull request head %s: unknown GitHub status %q", id, source, head, compared.Status)
		}
	}
	return true, nil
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
