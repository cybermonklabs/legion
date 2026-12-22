package daemon

import (
	"cmp"
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

const (
	// startReadCatchUpBound is how long the start read waits for the GitHub consumer to apply the
	// stream it found at boot (awaitGitHubBacklog) before it reads anyway: a backlog of hours of
	// events, as a daemon down that long leaves, drains in minutes, and a consumer that cannot
	// drain it holds the start read back no longer than this.
	startReadCatchUpBound = 30 * time.Minute
	// startReadCatchUpEvery is how often that wait reads the GitHub consumer, one read of the
	// daemon's own NATS consumer and none of GitHub.
	startReadCatchUpEvery = time.Second
)

// githubBacklog captures the notification stream's incarnation and last sequence, then checks
// whether the GitHub consumer has caught up to that same point.
type githubBacklog interface {
	GitHubTarget(ctx context.Context) (intake.GitHubCatchUpTarget, error)
	GitHubCaughtUp(ctx context.Context, target intake.GitHubCatchUpTarget) (intake.GitHubCatchUp, error)
}

// backlog is the GitHub backlog the start read waits on: a test's stand-in, else the intake
// consumers, else none.
func (w *workflowRuntime) backlog() githubBacklog {
	if w.githubBacklog != nil {
		return w.githubBacklog
	}
	if w.consumers != nil {
		return w.consumers
	}
	return nil
}

// awaitGitHubBacklog waits for the GitHub consumer to apply every message the notification stream
// held when the wait began, at the daemon's start (intake.Consumers.GitHubCaughtUp), reading it
// every startReadCatchUpEvery for at most startReadCatchUpBound, and answers whether it did. A
// daemon that was down leaves the events GitHub sent meanwhile stored on the stream, and its GitHub
// consumer applies them once it runs: a start read that ran before them would read what they
// bring and log it as recovered, so a recovered_by_boot_read line could not tell a lost event from
// one still waiting (backlog_caught_up). Past the bound, or where the stream's last sequence cannot
// be read, it logs a warning and answers false, and the start reads anyway. A runtime with no
// consumers waits for nothing and answers true; one whose ctx ends answers false.
func (w *workflowRuntime) awaitGitHubBacklog(ctx context.Context) bool {
	backlog := w.backlog()
	if backlog == nil {
		return true
	}
	bound, every := cmp.Or(w.catchUpBound, startReadCatchUpBound), cmp.Or(w.catchUpEvery, startReadCatchUpEvery)
	wait, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	target, err := backlog.GitHubTarget(wait)
	if err != nil {
		if ctx.Err() == nil {
			w.log.Warn("start read: the notification stream's last sequence could not be read, so the start reads without waiting for the GitHub backlog", "error", err)
		}
		return false
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	var read intake.GitHubCatchUp
	for wait.Err() == nil {
		read, err = backlog.GitHubCaughtUp(wait, target)
		if err == nil && read.CaughtUp && wait.Err() == nil {
			return true
		}
		select {
		case <-wait.Done():
		case <-tick.C:
		}
	}
	if ctx.Err() == nil {
		attrs := []any{"through", target.Through, "stream_created", target.StreamCreated, "pending", read.Waiting, "bound", bound.String()}
		if err != nil {
			attrs = append(attrs, "error", err)
		}
		w.log.Warn("start read: the GitHub backlog was not caught up; reading anyway", attrs...)
	}
	return false
}
