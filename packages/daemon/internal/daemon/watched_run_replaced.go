package daemon

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

const watchedRunsPage = 30

func (w *workflowRuntime) watchedRunReplaced(ctx context.Context, run intake.WatchedRun) (bool, error) {
	ctx = githubrate.WithCaller(ctx, callerWatchedRun)
	repository := w.repositories.serving(run.Workflow.Repository)
	github, err := implementClient(ctx, w.tokens, w.githubAPI, repository)
	if err != nil {
		return false, fmt.Errorf("mint the implement App token for %s: %w", repository.Owner(), err)
	}
	var page struct {
		Runs []struct {
			ID        int64     `json:"id"`
			Event     string    `json:"event"`
			StartedAt time.Time `json:"run_started_at"`
		} `json:"workflow_runs"`
	}
	path := fmt.Sprintf("/actions/workflows/%s/runs?branch=%s&per_page=%d", url.PathEscape(run.Workflow.File),
		url.QueryEscape(run.Branch), watchedRunsPage)
	if err := github.Get(ctx, path, &page); err != nil {
		return false, fmt.Errorf("read the runs of %s/%s on %s: %w", repository, run.Workflow.File, run.Branch, err)
	}
	for _, newer := range page.Runs {
		if newer.ID > int64(run.RunID) && slices.Contains(run.Workflow.Events, newer.Event) &&
			!newer.StartedAt.IsZero() && newer.StartedAt.Before(run.EndedAt) {
			return true, nil
		}
	}
	return false, nil
}
