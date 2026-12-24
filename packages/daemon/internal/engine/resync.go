package engine

import (
	"context"
	"time"
)

// Resync is a periodic reconcile of each live key from committed state: the backstop for an event
// that was lost before it became a task. Each Every, Live names the keys that may owe work, and
// Reconcile runs for each of them in turn, with the round's time; Reconcile submits whatever task
// the key's committed state calls for.
type Resync struct {
	Name      string
	Every     time.Duration
	Live      func(ctx context.Context) ([]Key, error)
	Reconcile func(ctx context.Context, key Key, at time.Time) error
}

// Resync runs r's rounds until ctx ends: the first one Every after the call, and the next Every
// after that one's tick, a tick a long round outlasts being dropped rather than queued. One round
// runs at a time and reconciles its keys one at a time, so a resync holds at most one worker. A
// failed Live or Reconcile is logged and the next round tries again. A resync with no name, no
// period, no Live or no Reconcile is logged and does not run.
func (e *Engine) Resync(ctx context.Context, r Resync) {
	if r.Name == "" || r.Every <= 0 || r.Live == nil || r.Reconcile == nil {
		e.log.Error("engine: a resync needs a name, a positive period, Live and Reconcile; it does not run",
			"resync", r.Name, "every", r.Every)
		return
	}
	ticker := time.NewTicker(r.Every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			e.resyncRound(ctx, r, e.now())
		}
	}
}

// resyncRound reconciles each key r's Live names now.
func (e *Engine) resyncRound(ctx context.Context, r Resync, at time.Time) {
	keys, err := r.Live(ctx)
	if err != nil {
		e.log.Warn("engine: a resync could not read its live keys", "resync", r.Name, "error", err)
		return
	}
	for _, key := range keys {
		if ctx.Err() != nil {
			return
		}
		if err := r.Reconcile(ctx, key, at); err != nil {
			e.log.Warn("engine: a resync could not reconcile a key", "resync", r.Name, "key", key.String(), "error", err)
		}
	}
}
