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

// githubBacklog is what the start read waits on (awaitGitHubBacklog): the notification stream's
// last sequence (intake.Consumers.DispatchTarget) and the GitHub consumer's reading against it
// (intake.Consumers.GitHubCaughtUp).
type githubBacklog interface {
	DispatchTarget(ctx context.Context) (int64, error)
	GitHubCaughtUp(ctx context.Context, through int64) (intake.GitHubCatchUp, error)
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
