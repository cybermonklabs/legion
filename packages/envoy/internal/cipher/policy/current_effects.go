package policy

import (
	"context"
	"log/slog"
)

// enqueue is part of the publication CAS. Losing candidates emit no effects. A pending
// queue owns only unacknowledged generations, not the process's publication history.
// It answers the effect's completion, which the worker closes once it has written this
// effect and every effect queued before it.
func (p *publication) enqueue(effect policyEffect) <-chan struct{} {
	p.generation++
	effect.generation = p.generation
	effect.done = make(chan struct{})
	pending := make([]policyEffect, len(p.effects)+1)
	copy(pending, p.effects)
	pending[len(p.effects)] = effect
	p.effects, p.lastEffect = pending, effect.done
	return effect.done
}

// laterEffect is the completion of the later of two effects one caller queued in turn: later
// where that publication queued one, else earlier. The worker writes effects in publication
// order, so later's closes only after earlier's.
func laterEffect(earlier, later <-chan struct{}) <-chan struct{} {
	if later != nil {
		return later
	}
	return earlier
}

func (c *Current) startEffects() {
	if len(c.state.Load().effects) != 0 && c.draining.CompareAndSwap(false, true) {
		go c.drainEffects()
	}
}

// drainEffects alone performs external work. Its lifetime is pending work, not the ticker's
// context: explicit refreshes and completed outcomes may publish after that context ends.
func (c *Current) drainEffects() {
	for {
		pending := c.state.Load().effects
		if len(pending) == 0 {
			c.draining.Store(false)
			// A publisher may have queued while ownership was still ours. Recheck after
			// release so that publication cannot lose its wake at the worker's exit.
			c.startEffects()
			return
		}
		effect := pending[0]
		for _, outcome := range effect.values {
			if outcome.err != nil {
				slog.Warn(ValueReadFailedMessage, "name", c.storeID(outcome.name), "version", outcome.key.version, "error", outcome.err)
			} else {
				slog.Info(ValueReadRecoveredMessage, "name", c.storeID(outcome.name), "version", outcome.key.version)
			}
		}
		c.writeChanges(effect.before, effect.next, effect.first)
		if effect.full {
			for _, name := range effect.next.redundantProxy {
				served := effect.next.Secrets[name]
				slog.Warn(ProxyKindRedundantMessage, "profile", name, "source", served.Profile.Source, "kind", served.Proxy)
			}
			if c.loader.Groups != nil {
				c.loader.Groups.Want(effect.groups)
			}
		}
		for {
			before := c.state.Load()
			next := *before
			next.drained = effect.generation
			// A fresh slice avoids retaining already-drained Set snapshots in the backing array.
			if len(before.effects) == 1 {
				next.effects = nil
			} else {
				next.effects = append([]policyEffect(nil), before.effects[1:]...)
			}
			if c.state.CompareAndSwap(before, &next) {
				break
			}
		}
		close(effect.done)
	}
}

// WaitEffects waits for the ordered effects of every publication visible at entry. Later
// publications do not extend the wait. It is a startup/test whole-prefix barrier: Refresh
// does not wait for effects, and RefreshOne carries its own publications' completion instead
// of sampling this prefix at return.
func (c *Current) WaitEffects(ctx context.Context) error {
	p := c.state.Load()
	if p.drained == p.generation {
		return nil
	}
	done := p.lastEffect
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
