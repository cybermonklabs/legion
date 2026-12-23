package daemon

import (
	"cmp"
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

const (
	startReadCatchUpBound = 30 * time.Minute
	startReadCatchUpEvery = time.Second
)

type githubBacklog interface {
	DispatchTarget(ctx context.Context) (int64, error)
	GitHubCaughtUp(ctx context.Context, through int64) (intake.GitHubCatchUp, error)
}

func (w *workflowRuntime) backlog() githubBacklog {
	if w.githubBacklog != nil {
		return w.githubBacklog
	}
	if w.consumers != nil {
		return w.consumers
	}
	return nil
}

// awaitGitHubBacklog lets the GitHub consumer apply events queued at startup before the
// listing decides whether a pull request needs a read. A read that races those events can
// repeat work they would have done. If the consumer cannot catch up, the bound keeps the
// outstanding reads from waiting indefinitely.
func (w *workflowRuntime) awaitGitHubBacklog(ctx context.Context) bool {
	backlog := w.backlog()
	if backlog == nil {
		return true
	}
	through, err := backlog.DispatchTarget(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.log.Warn("start read: the notification stream's last sequence could not be read, so the start reads without waiting for the GitHub backlog", "error", err)
		}
		return false
	}
	bound, every := cmp.Or(w.catchUpBound, startReadCatchUpBound), cmp.Or(w.catchUpEvery, startReadCatchUpEvery)
	deadline := time.Now().Add(bound)
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		read, err := backlog.GitHubCaughtUp(ctx, through)
		if err == nil && read.CaughtUp {
			return true
		}
		if !time.Now().Before(deadline) {
			attrs := []any{"through", through, "pending", read.Waiting, "bound", bound.String()}
			if err != nil {
				attrs = append(attrs, "error", err)
			}
			w.log.Warn("start read: the GitHub backlog was not caught up; reading anyway", attrs...)
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-tick.C:
		}
	}
}
