package daemon

import (
	"cmp"
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

const (
	startReadCatchUpBound = 30 * time.Second
	startReadCatchUpEvery = time.Second
)

type githubBacklog interface {
	StreamPoint(ctx context.Context) (intake.StreamPoint, error)
	GitHubCaughtUp(ctx context.Context, through int64, probe *intake.GitHubCatchUpProbe) (intake.GitHubCatchUp, error)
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
	bound := min(cmp.Or(w.catchUpBound, startReadCatchUpBound), startReadCatchUpBound)
	every := cmp.Or(w.catchUpEvery, startReadCatchUpEvery)
	catchUp, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	point, err := backlog.StreamPoint(catchUp)
	if err != nil {
		if ctx.Err() == nil {
			w.log.Warn("start read: the notification stream's last sequence could not be read, so the start reads without waiting for the GitHub backlog", "error", err)
		}
		return false
	}
	through := int64(point.Seq)
	probe := new(intake.GitHubCatchUpProbe)
	var waiting uint64
	var lastErr error
	tick := time.NewTicker(every)
	defer tick.Stop()
	for catchUp.Err() == nil {
		read, err := backlog.GitHubCaughtUp(catchUp, through, probe)
		if err == nil || read.Probed {
			waiting = read.Waiting
		}
		if err != nil {
			lastErr = err
		}
		if err == nil && read.CaughtUp {
			return true
		}
		if catchUp.Err() != nil {
			break
		}
		select {
		case <-catchUp.Done():
		case <-tick.C:
		}
	}
	if ctx.Err() == nil {
		attrs := []any{"through", through, "pending", waiting, "bound", bound.String()}
		if lastErr != nil {
			attrs = append(attrs, "error", lastErr)
		}
		w.log.Warn("start read: the GitHub backlog was not caught up; reading anyway", attrs...)
	}
	return false
}
