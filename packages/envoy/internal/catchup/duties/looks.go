package duties

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
)

const looksEvery = time.Minute

// Looks goes through the open looks for the mail of replaced sessions: at once when the duty is taken, and then once a
// minute. goThrough takes the look for one session a step further. A look that it cannot go through waits for the next
// pass and holds up no other. A pass is left out while serving returns an error, since a look decides who gets the mail.
func Looks(c clock.Clock, goThrough func(ctx context.Context, store *stores.Store, session string) error, serving func(context.Context) error) Work {
	return func(ctx context.Context, open func() (*stores.Store, error), held *Held) error {
		for {
			next := c.Now().Add(looksEvery)
			store, err := open()
			if err != nil {
				return err
			}
			if err := within(ctx, c, serving); err != nil {
				held.settings.Logger.Info("catch-up waits before it goes through the looks", "error", err)
			} else if err := passLooks(ctx, c, goThrough, store, held); err != nil {
				return err
			}
			if c.Sleep(ctx, next.Sub(c.Now())) != nil {
				return nil
			}
		}
	}
}

func passLooks(ctx context.Context, c clock.Clock, goThrough func(ctx context.Context, store *stores.Store, session string) error, store *stores.Store, held *Held) error {
	sessions, err := recorded(ctx, c, store, "look")
	if err != nil {
		return err
	}
	var failures failures
	each(ctx, len(sessions), func(i int) {
		failures.add(within(ctx, c, func(ctx context.Context) error { return goThrough(ctx, store, sessions[i]) }))
	})
	if ctx.Err() != nil {
		return nil
	}
	if failed, first := failures.all(); failed > 0 {
		held.settings.Logger.Warn("catch-up could not go through some looks and tries again in the next pass", "looks", len(sessions), "failed", failed, "error", first)
	}
	held.ran()
	return nil
}

func within(ctx context.Context, c clock.Clock, do func(context.Context) error) error {
	ctx, cancel := clock.WithShownTimeout(c, ctx, stepLimit)
	defer cancel()
	return do(ctx)
}
