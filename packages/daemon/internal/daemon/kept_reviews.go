package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubrest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func (w *workflowRuntime) keptFactsConfig(cfg *workflow.Config) {
	cfg.ResolveReview = w.resolveKeptReview
	cfg.HeadContains = w.headContains
	cfg.OpenPullRequestOn = w.openPullRequestOn
}

func (w *workflowRuntime) openPullRequestOn(ctx context.Context, repository, branch string) (*record.PullRequest, error) {
	repo, err := ghrepo.Parse("the repository of an issue", repository)
	if err != nil {
		return nil, err
	}
	serving := w.repositories.serving(repo)
	github, err := implementClient(ctx, w.tokens, w.githubAPI, serving)
	if err != nil {
		return nil, err
	}
	open, err := github.OpenPullRequestsOn(ctx, serving.Owner(), branch)
	if err != nil {
		return nil, fmt.Errorf("list the open pull requests of %s on %s: %w", branch, serving, err)
	}
	if len(open) != 1 {
		if len(open) > 1 {
			w.log.Warn("workflow: a joined task's branch has several open pull requests; none is taken as its prepared one",
				"repo", serving.String(), "recorded", repo.String(), "branch", branch, "open", len(open))
		}
		return nil, nil
	}
	pull := open[0]
	return &record.PullRequest{Repo: serving.String(), Number: pull.Number, Branch: pull.Head.Ref, Base: pull.Base.Ref, HeadSHA: pull.Head.SHA,
		Draft: pull.Draft, Failing: []string{}, Cancelled: []string{}, Mergeability: record.MergeabilityUnknown, MergeState: record.MergeStateUnknown}, nil
}

func (w *workflowRuntime) headContains(ctx context.Context, repository, head string, inputs map[string]string) (bool, error) {
	recorded, err := ghrepo.Parse("the repository of a task's pull request", repository)
	if err != nil {
		return false, err
	}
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
