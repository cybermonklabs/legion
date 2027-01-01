package agentrun

import (
	"context"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/backoff"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
)

func (r *runner) poke() {
	select {
	case r.poked <- struct{}{}:
	default:
	}
}

func (r *runner) tell(ctx context.Context) {
	for failures := 0; ; {
		select {
		case <-r.poked:
		default:
		}
		wait := commandTry
		if r.tellOnce(ctx) {
			failures = 0
		} else {
			failures++
			wait = backoff.Wait(retryDelay, failures)
		}
		for rests := true; rests; {
			select {
			case <-ctx.Done():
				return
			case <-r.poked:
				rests = false
			case <-time.After(wait):
				rests = failures == 0 && !r.reportWaits()
			}
		}
	}
}

func (r *runner) reportWaits() bool {
	requests, _ := r.savedRequests()
	return slices.ContainsFunc(requests, func(saved savedRequest) bool {
		return saved.unsentReport() && time.Since(saved.savedAt) > commandTry
	})
}

func (r *runner) tellOnce(ctx context.Context) (all bool) {
	r.telling.Lock()
	defer r.telling.Unlock()
	all = !r.sendSaved(ctx)
	if err := r.failure(r.journal.Save()); err != nil {
		r.log.Warn("the journal cannot be saved", "error", err)
		all = false
	}
	for _, end := range r.journal.Unconfirmed() {
		if i := slices.IndexFunc(end.Saved, r.holdsBack); i >= 0 {
			r.log.Warn("the end of a turn waits for the answer to a saved request", "turn", end.Turn, "key", end.Saved[i])
			return false
		}
		call, done := context.WithTimeout(ctx, launcherwire.DaemonTimeout)
		err := r.daemon.TurnEnded(call, end)
		done()
		if err == nil {
			err = r.failure(r.journal.Confirm(end.Turn))
		}
		if err != nil {
			r.log.Warn("the daemon has not confirmed the end of a turn", "turn", end.Turn, "error", err)
			return false
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	unsent := len(r.journal.Unconfirmed()) > 0
	if r.conversation != "" && r.endsUnsent != unsent {
		r.announce()
	}
	if !r.free() || unsent {
		return all
	}
	r.mu.Unlock()
	passed := r.passRefusalsOn(ctx)
	r.mu.Lock()
	if r.free() && passed {
		r.dropSaved()
	}
	return all && passed
}

func (r *runner) sendSaved(ctx context.Context) (left bool) {
	call, done := context.WithTimeout(ctx, launcherwire.DaemonTimeout)
	defer done()
	reports := r.forwardSaved(call, false)
	waits := r.forwardSaved(call, true)
	return reports || waits
}
