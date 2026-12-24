package engine

import (
	"context"
	"time"
)

type Resync struct {
	Name      string
	Every     time.Duration
	Live      func(ctx context.Context) ([]Key, error)
	Reconcile func(ctx context.Context, key Key, at time.Time) error
}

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
