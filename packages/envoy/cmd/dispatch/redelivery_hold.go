package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/redeliver"
)

// holdCarryInterval is how often each Dispatch process carries the webhook redelivery sweep's
// rate-limit hold (holdCarry), after the pass it makes at start.
const holdCarryInterval = 30 * time.Second

// holdCarry carries the webhook redelivery sweep's rate-limit hold across the release that moved
// the sweep from Dispatch to the Envoy listener (internal/redeliver), both ways, so that neither
// sweep asks GitHub inside a limit the other met:
//
//   - A build of Dispatch before that release swept the App webhook itself, and held its sweep by
//     the GitHub rate limits in Postgres (github_rate_limits): its own doubling backoff under
//     ratelimit.RedeliveryScope(hook), and the App's limit under githubapp.AppScope, which its App
//     client recorded at a limited answer of any call the App's key signs. The later of the two
//     still in force by the database's clock is carried into the hook's hold in the bucket, which
//     the listener's sweep reads before every request (redeliver.CarryHold).
//   - The listener's sweep holds every sweep through that hold. A hold still in force by the
//     database's clock is carried into ratelimit.RedeliveryScope(hook) (ratelimit.Store.Carry),
//     which that earlier build's sweep reads before every request, so a Dispatch rolled back to
//     that build waits it out. It is never carried into the App's scope: it holds redelivery
//     requests alone, and none of Dispatch's other calls as the App.
//
// Each carry keeps the later deadline of the two stores and the strikes of the later strike, so it
// shortens no hold and continues the run of strikes it carries, and writes nothing that changes
// nothing. Every process makes it, with no lease: both writes are idempotent, the bucket's a
// compare-and-set. It neither creates nor raises the bucket: a deployment no sweep has run in has
// none, and nothing to carry.
type holdCarry struct {
	limits *ratelimit.Store
	// open opens the redelivery bucket as it is, for one pass (openRedeliveryBucket).
	open   func(context.Context) (bus.KeyValue, error)
	hook   string
	logger *slog.Logger
}

// newHoldCarry is the carry of hook's hold for this process: limits on database's pool, and the
// bucket opened on natsClient's connection at each pass.
func newHoldCarry(natsClient *bus.Client, limits *ratelimit.Store, hook string) *holdCarry {
	return &holdCarry{limits: limits, open: openRedeliveryBucket(natsClient), hook: hook, logger: slog.Default()}
}

// errNATSNotConnected is the open of a pass while the process has no NATS connection, as at boot
// before the client's first connection: the pass carries nothing, and the next one tries again.
var errNATSNotConnected = errors.New("NATS is not connected, so the webhook redelivery bucket cannot be opened yet")

// openRedeliveryBucket opens the redelivery bucket on natsClient's connection at each call, as the
// listener's sweep opens it at each sweep: the client replaces a connection it lost, and a bucket
// opened on the old one answers nothing again. It creates and raises nothing (bus.OpenKeyValue).
func openRedeliveryBucket(natsClient *bus.Client) func(context.Context) (bus.KeyValue, error) {
	return func(ctx context.Context) (bus.KeyValue, error) {
		conn := natsClient.ConnectedConn()
		if conn == nil {
			return bus.KeyValue{}, errNATSNotConnected
		}
		return bus.OpenKeyValue(ctx, conn, natsClient.JS(), bus.WebhookRedeliveryBucket)
	}
}

// pass is one carry of the running loop (duty.RunWoken), and the time the next is due. A pass with
// no NATS connection is logged at INFO, as the merge-state reads log theirs, and any other carry
// that fails at WARN; each is made again at the next pass. One a shutdown cut short is not logged.
func (c *holdCarry) pass(ctx context.Context) time.Time {
	switch err := c.carry(ctx); {
	case err == nil || ctx.Err() != nil:
	case errors.Is(err, errNATSNotConnected):
		c.logger.Info("dispatch: webhook redelivery hold not carried yet", "hook", c.hook, "error", err)
	default:
		c.logger.Warn("dispatch: webhook redelivery hold not carried; the next pass carries it again", "hook", c.hook, "error", err)
	}
	return time.Now().Add(holdCarryInterval)
}

// carry carries the hold both ways once through the bucket as it is (carryWith), and nothing where
// no sweep has made the bucket.
func (c *holdCarry) carry(ctx context.Context) error {
	kv, err := c.open(ctx)
	if bus.BucketMissing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = c.carryWith(ctx, kv)
	return err
}

// carryWith carries the hold both ways once through kv: the ledger's into the bucket, then the
// hold the bucket keeps after that into the ledger, so the two stores end the pass holding the
// same deadline. It answers the hold the bucket keeps after the carry. The backoff's row is carried
// while it is in force and for ratelimit.StrikeReset after it ends, the hour both sides' rules keep
// a run of strikes for (redeliver's hold.struck, the ledger's Strike), so a limit met soon after on
// the other side doubles that run rather than starting again at one minute; so a listener that
// cleared its hold after a clean sweep gets the run back from the ledger until that hour is past.
func (c *holdCarry) carryWith(ctx context.Context, kv bus.KeyValue) (redeliver.Hold, error) {
	scope := ratelimit.RedeliveryScope(c.hook)
	var from redeliver.Hold
	backoff, found, err := c.limits.Get(ctx, scope)
	if err != nil {
		return redeliver.Hold{}, err
	}
	if found && backoff.Until.After(time.Now().Add(-ratelimit.StrikeReset)) {
		from = redeliver.Hold{Until: backoff.Until, Strikes: backoff.Strikes, StruckAt: backoff.StruckAt}
	}
	app, found, err := c.limits.InForce(ctx, githubapp.AppScope)
	if err != nil {
		return redeliver.Hold{}, err
	}
	if found && app.Until.After(from.Until) {
		from.Until = app.Until
	}
	held, wrote, err := redeliver.CarryHold(ctx, kv, c.hook, from)
	if err != nil {
		return redeliver.Hold{}, err
	}
	if wrote {
		c.logger.Info("dispatch: webhook redelivery hold carried from the GitHub rate limits into the listener's bucket",
			"hook", c.hook, "until", held.Until.Format(time.RFC3339Nano), "strikes", held.Strikes)
	}
	wrote, err = c.limits.Carry(ctx, scope, held.Until, held.Strikes, held.StruckAt)
	if err != nil {
		return redeliver.Hold{}, err
	}
	if wrote {
		c.logger.Info("dispatch: webhook redelivery hold carried from the listener's bucket into the GitHub rate limits",
			"hook", c.hook, "scope", scope, "until", held.Until.Format(time.RFC3339Nano), "strikes", held.Strikes)
	}
	return held, nil
}

// redeliveryHook reads DISPATCH_REDELIVERY_HOOK, the hook whose hold Dispatch carries (holdCarry):
// blank is the App hook, and any other value is refused, naming the setting, unless
// redeliver.ValidHook takes it.
func redeliveryHook(env settingValues) (string, error) {
	hook := strings.TrimSpace(env.get("DISPATCH_REDELIVERY_HOOK"))
	if hook == "" {
		return "", nil
	}
	if err := redeliver.ValidHook(hook); err != nil {
		return "", fmt.Errorf("DISPATCH_REDELIVERY_HOOK: %w", err)
	}
	return hook, nil
}
