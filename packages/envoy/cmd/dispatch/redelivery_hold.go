package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/redeliver"
)

const holdCarryInterval = 30 * time.Second

type holdCarry struct {
	limits *ratelimit.Store
	open   func(context.Context) (bus.KeyValue, error)
	hook   string
	logger *slog.Logger
	// report reports each App limit the carry records in the App's github_rate message
	// (recordAppHold); nil reports none.
	report func(limitstate.Limit)
}

func newHoldCarry(natsClient *bus.Client, limits *ratelimit.Store, hook string) *holdCarry {
	return &holdCarry{limits: limits, open: openRedeliveryBucket(natsClient), hook: hook, logger: slog.Default()}
}

var errNATSNotConnected = errors.New("NATS is not connected, so the webhook redelivery bucket cannot be opened yet")

func openRedeliveryBucket(natsClient *bus.Client) func(context.Context) (bus.KeyValue, error) {
	return func(ctx context.Context) (bus.KeyValue, error) {
		conn := natsClient.ConnectedConn()
		if conn == nil {
			return bus.KeyValue{}, errNATSNotConnected
		}
		return bus.OpenKeyValue(ctx, conn, natsClient.JS(), bus.WebhookRedeliveryBucket)
	}
}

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
	// An App limit the sweep met stays owed in the bucket until Dispatch acknowledges its forward.
	// The carry stores it in the App's ledger as the forward does, so Dispatch's own App calls hold
	// for it whether or not a sweep runs again, as they did when Dispatch's sweep stored the limit at
	// the refusal. It reads the sweep's deadline on Dispatch's clock, as it reads the hold's Until.
	if err := redeliver.CarryAppHolds(ctx, kv, c.hook, func(primary bool, until time.Time) error {
		return recordAppHold(ctx, c.limits, primary, time.Until(until), c.report)
	}); err != nil {
		return redeliver.Hold{}, err
	}
	return held, nil
}

// listenerAppHolds carries, before an App call of a Dispatch client, an App limit the listener's
// webhook redelivery sweep met and still owes Dispatch in its bucket (redeliver.CarryAppHolds)
// into the GitHub rate limits, as the forward and the carry store it (recordAppHold). Main's
// Dispatch ran the sweep and wrote such a limit to the rate limits before the sweep's refusal
// returned, so its other App calls held at once; here the sweep forwards it over NATS, and while
// that forward fails the limit waits in the bucket, for the carry every holdCarryInterval. Reading
// the bucket before each App call closes that wait.
//
// It keeps the bucket's handle it opened until a read of it fails. A process whose NATS is not
// connected, or that finds no bucket (no listener of this release ran), reads no limit and holds
// no call. It answers nothing from memory, so no call goes out past a limit the bucket owes.
type listenerAppHolds struct {
	open   func(context.Context) (bus.KeyValue, error)
	limits *ratelimit.Store
	hook   string
	report func(limitstate.Limit)

	mu     sync.Mutex
	kv     bus.KeyValue
	opened bool
}

// newListenerAppHolds answers the App holds of githubapp.WithAppHolds for the listener's sweep of
// hook, over natsClient and limits; nil where either is nil, which holds nothing.
func newListenerAppHolds(natsClient *bus.Client, limits *ratelimit.Store, hook string, report func(limitstate.Limit)) githubapp.AppHolds {
	if natsClient == nil || limits == nil {
		return nil
	}
	return (&listenerAppHolds{open: openRedeliveryBucket(natsClient), limits: limits, hook: hook, report: report}).carry
}

func (h *listenerAppHolds) bucket(ctx context.Context) (bus.KeyValue, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.opened {
		return h.kv, nil
	}
	kv, err := h.open(ctx)
	if err != nil {
		return bus.KeyValue{}, err
	}
	h.kv, h.opened = kv, true
	return kv, nil
}

func (h *listenerAppHolds) forget() {
	h.mu.Lock()
	h.kv, h.opened = bus.KeyValue{}, false
	h.mu.Unlock()
}

func (h *listenerAppHolds) carry(ctx context.Context) (bool, error) {
	kv, err := h.bucket(ctx)
	switch {
	case errors.Is(err, errNATSNotConnected) || bus.BucketMissing(err):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("open the webhook redelivery bucket: %w", err)
	}
	carried := false
	err = redeliver.CarryAppHolds(ctx, kv, h.hook, func(primary bool, until time.Time) error {
		wait := time.Until(until)
		if wait <= 0 {
			return nil
		}
		if err := recordAppHold(ctx, h.limits, primary, wait, h.report); err != nil {
			return err
		}
		carried = true
		return nil
	})
	if err != nil {
		h.forget()
		return carried, fmt.Errorf("carry the App limit the webhook redelivery sweep owes Dispatch: %w", err)
	}
	return carried, nil
}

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
