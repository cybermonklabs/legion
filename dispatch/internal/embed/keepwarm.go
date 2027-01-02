package embed

import (
	"context"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

const keepWarmText = "keep warm"

// KeepWarmClock is the clock KeepWarm waits on, which clock.Real() and a test's fake clock each fit.
type KeepWarmClock interface {
	Now() time.Time
	NewTimerAt(at time.Time) clock.Timer
}

// KeepWarm sends a short fixed query embedding through target whenever the endpoint host it calls
// has had no call from this process for interval, until ctx ends. Its calls are calls of the host
// like any other, so each restarts the interval, and any other call to the host, a search's, the
// embedding queue's, or one to another deployment of the host, holds the next keep-warm call off
// until the host has been idle for interval again. target is an AzureClient because only it keeps
// a record of its host's calls. KeepWarm returns at once where target is nil or interval is not
// positive. A call that fails is logged on log, and the next attempt waits a full interval after
// it ends, even when a sign-in failure posted no call to the host.
func KeepWarm(ctx context.Context, c KeepWarmClock, interval time.Duration, target *AzureClient, log *slog.Logger) {
	if target == nil || interval <= 0 {
		return
	}
	lastAttemptEnd := c.Now()
	for {
		last, quiet := target.activity.quiet()
		if last.Before(lastAttemptEnd) {
			last = lastAttemptEnd
		}
		due := last.Add(interval)
		if quiet && !c.Now().Before(due) {
			if _, err := target.Embed(ctx, []string{keepWarmText}, InputQuery); err != nil && ctx.Err() == nil {
				log.Warn("dispatch: a keep-warm call to the embedder failed", "identity", target.Identity(), "error", err)
			}
			lastAttemptEnd = c.Now()
			continue
		}
		if !quiet {
			due = c.Now().Add(interval)
		}
		timer := c.NewTimerAt(due)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C():
		}
	}
}
