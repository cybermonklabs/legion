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
	// the refusal. It holds until the end GitHub stated, on the database's clock, not until the
	// sweep's deadline on any clock of the sweep's (redeliver.CarryAppHolds), and clears the limit
	// only where it reports it (c.report), so a process that cannot report it leaves it owed for the
	// server's carry.
	if err := redeliver.CarryAppHolds(ctx, kv, c.hook, func(carried redeliver.CarriedAppHold) (time.Time, error) {
		return recordAppHold(ctx, c.limits, carried, c.report)
	}, c.report != nil); err != nil {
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
// the bucket before each App call closes that wait. The client reads the rate limits after the
// bucket (githubapp.WithAppHolds), and a carry commits a limit to them before it clears it from the
// bucket, so a limit another process carries between the two reads holds the call. A carried limit
// holds until the end GitHub stated, plus a second, on the database's clock (redeliver.AppHoldEnd),
// so no clock of the sweep's enters it. The limit that leaves (B2): a carried App hold ends within
// 1 s plus the database clock's difference from GitHub's of GitHub's stated end; if early, each
// App-JWT call sent in that window may be refused (no code bounds calls in flight); if late, calls
// wait up to that long; on Dispatch's App JWT.
//
// It also keeps the end of each App limit the process met or carried (held), and holds every App
// call of the process until then, whether or not the limit's record in the rate limits landed: a
// carried limit until its end (carried), and a refusal GitHub answered any App call of the process
// with for GitHub's wait from when the answer came (refused), before the client records it in the
// rate limits, which may be slow or fail.
//
// It keeps the bucket's handle it opened until a read of it fails. While it cannot read what the
// bucket owes (the process has no NATS client, NATS is not connected, no bucket is there, or a read
// fails), it lets this process's App calls go out one at a time (blind): each waits until the call
// ahead of it has ended, every trip of it answered and any limit GitHub gave recorded in the rate
// limits, before it reads them (githubapp.AppHolds), so a refusal the call ahead met holds it. The
// wait has no deadline of its own: it lasts until the call ahead releases the slot, which the
// client does by that call's own deadline and the record's even while it hangs, or until the
// caller ends, and then the call is not sent (githubapp.ErrAppCallNotAdmitted), as main's call
// ended with its caller. The limit that leaves (A1): while Dispatch cannot read the bucket, its
// App-JWT calls go one at a time per process; a call waits at most until the call ahead of it is
// answered, and a caller whose remaining deadline is shorter than that wait plus GitHub's answer
// time can fail where main's would succeed; at most 1 refused App-JWT request per process per
// GitHub-stated wait. While the bucket can be read, App calls go out together, as main's did.
type listenerAppHolds struct {
	open   func(context.Context) (bus.KeyValue, error)
	limits *ratelimit.Store
	hook   string
	report func(limitstate.Limit)
	// slot holds the one App call of this process that may be in flight while the bucket cannot be
	// read.
	slot chan struct{}
	// now is the process's clock for the ends it keeps; time.Now outside tests.
	now func() time.Time
	// queued, where set, is called as an App call begins to wait for the slot; nil outside tests.
	queued func()

	mu     sync.Mutex
	kv     bus.KeyValue
	opened bool

	ends sync.Mutex
	// heldUntil is the latest end of an App limit the process met or carried; heldAt is when the
	// process learned it. Every App call of the process is held until heldUntil.
	heldUntil, heldAt time.Time
	// carriedUntil is, for each cause (primary or not), the latest limit a carry handed the
	// process: its end on the sweep's clock, which names it, and the end the process holds it until
	// on its own clock, so that a limit the bucket still owes, carried again, holds no longer.
	carriedUntil map[bool]carriedLimit
	// recordedUntil is, for each cause, the latest end on the sweep's clock of a carried limit the
	// process recorded in the rate limits, so that a limit the bucket still owes is recorded once.
	recordedUntil map[bool]time.Time
	// owner is the generation of the App call that holds the slot, zero where none does, and taken
	// the last generation handed out, so that a release frees the slot only for the call that
	// took it (release).
	owner, taken uint64
}

// carriedLimit is a limit a carry handed the process (listenerAppHolds.carriedUntil).
type carriedLimit struct{ until, end time.Time }

// newListenerAppHolds answers the App holds of githubapp.WithAppHolds for the listener's sweep of
// hook, over natsClient and limits; nil where limits is nil, which holds nothing, as a client with
// no shared limits reads none. With no natsClient it cannot read the bucket, so every App call goes
// out blind. A process builds one and gives it to each of its App clients, so that its blind calls
// go out one at a time.
func newListenerAppHolds(natsClient *bus.Client, limits *ratelimit.Store, hook string, report func(limitstate.Limit)) githubapp.AppHolds {
	holds := newProcessAppHolds(natsClient, limits, hook, report)
	if holds == nil {
		return nil
	}
	return holds.read
}

// newProcessAppHolds is newListenerAppHolds's App holds; nil where limits is nil.
func newProcessAppHolds(natsClient *bus.Client, limits *ratelimit.Store, hook string, report func(limitstate.Limit)) *listenerAppHolds {
	if limits == nil {
		return nil
	}
	var open func(context.Context) (bus.KeyValue, error)
	if natsClient != nil {
		open = openRedeliveryBucket(natsClient)
	}
	return newBucketAppHolds(open, limits, hook, report)
}

// errNoNATSClient and errNoRedeliveryBucket are the reads of the bucket a process cannot make, with
// no NATS client or with no bucket there; read lets the call go out blind and logs neither.
var (
	errNoNATSClient       = errors.New("this process has no NATS client")
	errNoRedeliveryBucket = errors.New("no webhook redelivery bucket")
)

func newBucketAppHolds(open func(context.Context) (bus.KeyValue, error), limits *ratelimit.Store, hook string, report func(limitstate.Limit)) *listenerAppHolds {
	return &listenerAppHolds{open: open, limits: limits, hook: hook, report: report, slot: make(chan struct{}, 1), now: time.Now}
}

// read carries what the bucket owes within githubapp.AppHoldsTimeout, and answers a hold
// (*githubapp.RateLimitError, Held) until the latest end of an App limit the process met or
// carried. Past it, where it read the bucket, it admits the call with no slot. Where it could not,
// it waits for the slot as long as ctx allows (take). Each admission takes a refusal GitHub answers
// the call with (refused).
func (h *listenerAppHolds) read(ctx context.Context) (githubapp.AppAdmission, error) {
	bounded, cancel := context.WithTimeout(ctx, githubapp.AppHoldsTimeout)
	err := h.carry(bounded)
	cancel()
	if held := h.held(); held != nil {
		return githubapp.AppAdmission{}, held
	}
	if err == nil {
		return githubapp.AppAdmission{Refused: h.refused}, nil
	}
	if errors.Is(err, errNATSNotConnected) || errors.Is(err, errNoNATSClient) || errors.Is(err, errNoRedeliveryBucket) {
		err = nil
	}
	return h.take(ctx, err)
}

// take waits, as long as ctx allows, until no other App call of the process holds the slot, and
// answers the release of the slot with err, or the hold of a limit the process met or carried
// meanwhile; where ctx ends first, it answers githubapp.ErrAppCallNotAdmitted and no slot.
func (h *listenerAppHolds) take(ctx context.Context, err error) (githubapp.AppAdmission, error) {
	if h.queued != nil {
		h.queued()
	}
	select {
	case h.slot <- struct{}{}:
	case <-ctx.Done():
		return githubapp.AppAdmission{}, errors.Join(err, fmt.Errorf("%w: wait for the App call in flight while the webhook redelivery bucket cannot be read: %w",
			githubapp.ErrAppCallNotAdmitted, context.Cause(ctx)))
	}
	h.ends.Lock()
	h.taken++
	generation := h.taken
	h.owner = generation
	h.ends.Unlock()
	release := func() { h.release(generation) }
	if held := h.held(); held != nil {
		release()
		return githubapp.AppAdmission{}, held
	}
	return githubapp.AppAdmission{Release: release, Refused: h.refused}, err
}

// release frees the slot for the App call of generation, where that call still holds it: a
// release that comes again, or late (the call's bound freed the slot, and the call ended later),
// frees nothing another call has taken since.
func (h *listenerAppHolds) release(generation uint64) {
	h.ends.Lock()
	defer h.ends.Unlock()
	if h.owner != generation {
		return
	}
	h.owner = 0
	<-h.slot
}

// held answers the hold of the latest end of an App limit the process met or carried, nil where
// it has passed.
func (h *listenerAppHolds) held() *githubapp.RateLimitError {
	h.ends.Lock()
	defer h.ends.Unlock()
	if wait := h.heldUntil.Sub(h.now()); wait > 0 {
		return &githubapp.RateLimitError{Wait: wait, Scope: githubapp.AppScope, Held: true, Recorded: h.heldAt}
	}
	return nil
}

// holdLocked holds the process's App calls until end, where it is later than the end they are
// held until; at is when the process learned of the limit.
func (h *listenerAppHolds) holdLocked(at, end time.Time) {
	if end.After(h.heldUntil) {
		h.heldUntil, h.heldAt = end, at
	}
}

// refused takes a refusal GitHub answered an App call of the process with, as the answer came
// (githubapp.AppAdmission.Refused): it holds every App call of the process for GitHub's wait from
// then, whether or not the refusal's record in the rate limits lands, and however long it takes.
func (h *listenerAppHolds) refused(wait time.Duration) {
	h.ends.Lock()
	defer h.ends.Unlock()
	now := h.now()
	h.holdLocked(now, now.Add(wait))
}

// carried takes an App limit a carry handed the process, and answers whether the process recorded
// it in the rate limits already. It holds the process's App calls until the limit's End, or, where
// GitHub stated no end, for its Wait from when the process first read it; a limit the bucket still
// owes, carried again, holds no longer than the first time, and a limit that has ended holds
// nothing.
func (h *listenerAppHolds) carried(carried redeliver.CarriedAppHold) bool {
	h.ends.Lock()
	defer h.ends.Unlock()
	if seen := h.carriedUntil[carried.Primary]; carried.Until.After(seen.until) {
		now := h.now()
		end := carried.End
		if end.IsZero() {
			end = now.Add(carried.Wait)
		}
		if h.carriedUntil == nil {
			h.carriedUntil = make(map[bool]carriedLimit)
		}
		h.carriedUntil[carried.Primary] = carriedLimit{until: carried.Until, end: end}
		h.holdLocked(now, end)
	}
	return !carried.Until.After(h.recordedUntil[carried.Primary])
}

// recorded notes that the process recorded the carried limit in the rate limits (carried).
func (h *listenerAppHolds) recorded(carried redeliver.CarriedAppHold) {
	h.ends.Lock()
	defer h.ends.Unlock()
	if carried.Until.After(h.recordedUntil[carried.Primary]) {
		if h.recordedUntil == nil {
			h.recordedUntil = make(map[bool]time.Time)
		}
		h.recordedUntil[carried.Primary] = carried.Until
	}
}

func (h *listenerAppHolds) bucket(ctx context.Context) (bus.KeyValue, error) {
	if h.open == nil {
		return bus.KeyValue{}, errNoNATSClient
	}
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

// carry carries what the bucket owes into the rate limits, and clears it where it reports it
// (h.report). It holds the process's App calls for each limit it read (carried) before it stores
// it, so a store that fails still holds them for the limit read, and stores a limit it recorded
// before no more. It answers errNATSNotConnected, errNoNATSClient or errNoRedeliveryBucket where
// it cannot read the bucket for those reasons.
func (h *listenerAppHolds) carry(ctx context.Context) error {
	kv, err := h.bucket(ctx)
	switch {
	case bus.BucketMissing(err):
		return fmt.Errorf("%w: %w", errNoRedeliveryBucket, err)
	case errors.Is(err, errNATSNotConnected), errors.Is(err, errNoNATSClient):
		return err
	case err != nil:
		return fmt.Errorf("open the webhook redelivery bucket: %w", err)
	}
	err = redeliver.CarryAppHolds(ctx, kv, h.hook, func(carried redeliver.CarriedAppHold) (time.Time, error) {
		if h.carried(carried) {
			return time.Time{}, nil
		}
		end, err := recordAppHold(ctx, h.limits, carried, h.report)
		if err != nil {
			return time.Time{}, err
		}
		h.recorded(carried)
		return end, nil
	}, h.report != nil)
	if err != nil {
		h.forget()
		return fmt.Errorf("carry the App limit the webhook redelivery sweep owes Dispatch: %w", err)
	}
	return nil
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
