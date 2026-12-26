package activityoverview

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

const (
	// PassGap is the least time from the start of one pass to the start of the next, whatever
	// wakes it: changes that arrive sooner collapse into the one pass at the end of the gap.
	PassGap = 5 * time.Second
	// PassTimeout bounds one pass, so a pass that cannot finish gives way to the next rather than
	// holding the loop.
	PassTimeout = 2 * time.Minute
	// LivenessInterval is a pass at constant cost that proves the loop still runs. It rescans
	// nothing a change source can name: a pass with nothing changed writes nothing but its time.
	LivenessInterval = 15 * time.Minute
)

const (
	passFailedLine = "dispatch: the Overview's issue rows are behind; Dispatch tries again"
	passCaughtUp   = "dispatch: the Overview's issue rows are current again"
)

// Run keeps the Overview's derived rows from the issue changes `wake` names, with a pass at boot
// and after each LISTEN, as every derived table of this server is kept. It returns when ctx ends.
func Run(ctx context.Context, tables *Tables, wake <-chan struct{}) {
	pass := &pass{tables: tables}
	duty.RunWoken(ctx, duty.WokenLoop{
		Wake:   wake,
		MinGap: PassGap,
		Pass: func(ctx context.Context) time.Time {
			next := time.Now().Add(LivenessInterval)
			if backlog := pass.run(ctx); backlog {
				// The batch came back full, so more changed than one pass carries. The next pass
				// is due at once rather than at the timed tick: the batch bounds the work of a
				// pass, and it must not become a wait for the clock.
				return time.Now()
			}
			return next
		},
	})
}

type pass struct {
	tables *Tables
	behind bool
}

// run fills the rows once. A pass that fails leaves the rows of the pass before it and says why,
// so the figures state their age instead of showing nothing, and the next wake tries again.
func (p *pass) run(ctx context.Context) (backlog bool) {
	passCtx, cancel := context.WithTimeout(ctx, PassTimeout)
	defer cancel()
	// The pass this worker read before it tried, which fences the failure write below: a mark
	// lands only while this is still the published pass.
	saw, read := p.tables.LastPass(passCtx)
	if read != nil {
		saw = Source{Missing: true}
	}
	changed, backlog, err := p.tables.fill(passCtx, time.Now().UTC())
	switch {
	case ctx.Err() != nil:
		return false
	case err != nil:
		if !p.behind {
			slog.Error(passFailedLine, "timeout", PassTimeout.String(), "error", err)
		}
		p.behind = true
		if noted := p.tables.recordFailure(ctx, saw, "its last pass did not finish", time.Now().UTC()); noted != nil {
			slog.Error("dispatch: the Overview could not record its failed pass", "error", noted)
		}
	default:
		if p.behind {
			slog.Info(passCaughtUp)
		}
		p.behind = false
		if changed > 0 {
			slog.Info("dispatch: the Overview's issue rows changed", "rows", changed, "backlog", backlog)
		}
	}
	return backlog
}
