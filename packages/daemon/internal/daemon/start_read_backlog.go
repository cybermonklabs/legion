package daemon

import (
	"cmp"
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

const (
	startReadCatchUpBound = 30 * time.Minute
	startReadCatchUpEvery = time.Second
)

type githubBacklog interface {
	StreamPoint(ctx context.Context) (intake.StreamPoint, error)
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

func (w *workflowRuntime) awaitGitHubBacklog(ctx context.Context) bool {
	backlog := w.backlog()
	if backlog == nil {
		return true
	}
	point, err := backlog.StreamPoint(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.log.Warn("start read: the notification stream's last sequence could not be read, so the start reads without waiting for the GitHub backlog", "error", err)
		}
		return false
	}
	through := int64(point.Seq)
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
