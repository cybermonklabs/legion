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
	// carried hands the process's App holds (listenerAppHolds.carried) each App limit the carry
	// read, before it stores it; nil hands none.
	carried func(redeliver.CarriedAppHold)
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
	// the refusal. It holds for GitHub's wait as the sweep measured it, not for the sweep's deadline
	// on Dispatch's clock (redeliver.CarryAppHolds), and clears the limit only where it reports it
	// (c.report), so a process that cannot report it leaves it owed for the server's carry.
	if err := redeliver.CarryAppHolds(ctx, kv, c.hook, func(carried redeliver.CarriedAppHold) error {
		if c.carried != nil {
			c.carried(carried)
		}
		return recordAppHold(ctx, c.limits, carried.Primary, carried.Wait, carried.At, carried.Until, c.report)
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
// bucket, so a limit another process carries between the two reads holds the call.
//
// It keeps the bucket's handle it opened until a read of it fails. While it cannot read what the
// bucket owes (the process has no NATS client, NATS is not connected, no bucket is there, or a read
// fails), it lets this process's App calls go out one at a time (blind): each waits until the call
// before it has ended, every trip of it answered and any limit GitHub gave recorded in the rate
// limits, before it reads them (githubapp.AppHolds). A call waits at most until its admission
// deadline, half the time its own deadline and its caller leave it, and then goes out without the
// slot, as main's call went at once. A call whose caller cancels while it waits for the slot, at
// most half its deadline, is not sent (githubapp.ErrAppCallNotAdmitted); main's call ended with its
// caller too. A call that hangs frees its slot by its own deadline and the record's. It also keeps
// the end of each App limit the process met or carried (held), and holds every App call of the
// process until then, whether or not the limit's record in the rate limits landed. So while the
// bucket cannot be read, each refusal holds this process's App calls for GitHub's stated wait:
// at most 1 refused App-JWT request per such wait per process, plus 1 for each queued App-JWT call
// that reaches half its deadline while the call before it has no answer; on Dispatch's App JWT.
// Calls GitHub accepts go out as on main, one after another. It answers nothing from memory past
// those ends, so no call goes out past a limit the bucket owes that it read.
//
// A carried limit's end can come early: the carry measures GitHub's wait on the sweep's clock,
// which may be more than redeliver's clock allowance apart from Dispatch's. So from the end of each
// limit the process carried (carried) or met, and of each App hold a call of the process read in
// the rate limits, which another process may have carried (ledgerHeld), its App calls go out one at
// a time again until GitHub answers one without a refusal, or until githubapp.AppEndHorizon (1 h)
// past the end on the rate limits' clock (serial): the first call takes the slot, the others wait
// for its answer, and a refusal holds them all (held). Then they go out freely again. The rate
// limits name a hold's end after it has passed too, for the horizon, in the read each App call
// makes anyway (githubapp.LimitEnds), so this holds in a process that never read the hold while it
// held: its first App call past the end goes alone, once for each end. A carry writes the end of a
// limit that has already ended there too (recordAppHold). A process whose first App call comes
// later than the horizon goes as main's did, with no wait. The limit that leaves is
// githubapp.AppEndHorizon's: past an end that came early by more than the horizon, each App-JWT
// call a process has in flight before GitHub's first refusal is recorded may be refused; on
// Dispatch's App JWT. No code bounds how many App calls a process has in flight.
// A call that took no slot checks again after its last read of a hold, just before it goes out
// (sending), and takes the slot where such an end is set, come or not: so a call that read the
// bucket just before the end and the rate limits just past it still goes one at a time. The answer
// that lets them go freely again also wakes every call that waits for the slot only because they
// went one at a time (free), and those go at once. That costs at most one App call's round trip of
// waiting after each such end, and leaves this limit: at most 1 refused App-JWT request per early
// end per process, plus 1 for each queued App-JWT call that reaches half its deadline while the
// first call has no answer; on Dispatch's App JWT. With default timeouts, the extra refusals need
// GitHub to take more than about 10 s to answer the first call. Each hold a refusal gives ends at
// GitHub's end, its wait from when the answer came (githubapp.AppCallEnd), not from when the call
// released its slot.
type listenerAppHolds struct {
	open   func(context.Context) (bus.KeyValue, error)
	limits *ratelimit.Store
	hook   string
	report func(limitstate.Limit)
	// slot holds the one App call of this process that may be in flight while the bucket cannot be
	// read, or while the end of a limit the process carried, met or read may have come early.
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
	// serialAfter is the end past which the process's App calls go one at a time until GitHub
	// answers one without a refusal, or until githubapp.AppEndHorizon past it (serial); zero where
	// they go freely.
	serialAfter time.Time
	// free is closed as serialAfter is cleared, to wake every call that waits for the slot only
	// because the process's App calls went one at a time; nil while serialAfter is zero.
	free chan struct{}
	// carriedUntil is, for each cause (primary or not), the latest end on the sweep's clock of a
	// limit a carry handed the process, so that a limit the bucket still owes, carried again, arms
	// nothing.
	carriedUntil map[bool]time.Time
	// ledgerEnd is the latest end, on the rate limits' clock, of an App hold a call of the process
	// read there and armed (ledgerHeld), so that each end arms once.
	ledgerEnd time.Time
}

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

// newProcessAppHolds is newListenerAppHolds's App holds, for a process whose periodic carry
// (holdCarry) hands them each limit it carries (carried); nil where limits is nil.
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
// carried. Past it, it answers no slot where it read the bucket and no end may have come early.
// Otherwise it waits, as long as ctx allows, until no other such App call of this process is in
// flight, and answers the release of the slot that lets the next one go, or the hold a limit that
// call met gave; where ctx ends first, it answers githubapp.ErrAppCallNotAdmitted and no slot, and
// the client sends the call without the slot where the call's admission deadline ended ctx, or
// nothing where its caller did. An admitted call hands each App hold it then reads in the rate
// limits to ledgerHeld, and one it let go with no slot is admitted once more before it goes out
// (sending).
// A call that waits only because the process's App calls go one at a time goes at once with no
// slot where the answer that ends that wakes it (free).
func (h *listenerAppHolds) read(ctx context.Context) (githubapp.AppAdmission, error) {
	bounded, cancel := context.WithTimeout(ctx, githubapp.AppHoldsTimeout)
	err := h.carry(bounded)
	cancel()
	blind := err != nil
	if errors.Is(err, errNATSNotConnected) || errors.Is(err, errNoNATSClient) || errors.Is(err, errNoRedeliveryBucket) {
		err = nil
	}
	for {
		if held := h.held(); held != nil {
			return githubapp.AppAdmission{}, held
		}
		serial, free := h.serial(false)
		if !blind && !serial {
			return githubapp.AppAdmission{LedgerHold: h.ledgerHeld, Sending: h.sending}, nil
		}
		if blind {
			free = nil
		}
		if admitted, taken, admitErr := h.take(ctx, err, free); taken {
			return admitted, admitErr
		}
	}
}

// sending admits once more an App call that read let go with no slot, once the client's last read
// of the rate limits let it go too, just before it goes out (githubapp.AppAdmission.Sending). It
// answers the hold of a limit the process met or carried since, as read does. Where an end past
// which the process's App calls go one at a time is armed, come or not (armed), it takes the slot
// as read does: so an App call that read the bucket just before such an end and the rate limits
// just past it still goes one at a time, and a call that reads the end in time is held by it. A
// call the answer that clears the end wakes (free) goes at once with no slot. It reads neither the
// bucket nor the rate limits.
func (h *listenerAppHolds) sending(ctx context.Context) (githubapp.AppAdmission, error) {
	for {
		if held := h.held(); held != nil {
			return githubapp.AppAdmission{}, held
		}
		armed, free := h.serial(true)
		if !armed {
			return githubapp.AppAdmission{}, nil
		}
		if admitted, taken, err := h.take(ctx, nil, free); taken {
			return admitted, err
		}
	}
}

// take waits, as long as ctx allows, until no other App call of the process holds the slot, and
// answers the release of the slot with err, or the hold a limit the process met or carried gives;
// where ctx ends first (the call's admission deadline, or its caller), it answers
// githubapp.ErrAppCallNotAdmitted and no slot. Where free closes first (ended: the process's App
// calls go freely again), it answers taken false and no slot, and the caller decides again; a nil
// free never closes.
func (h *listenerAppHolds) take(ctx context.Context, err error, free <-chan struct{}) (githubapp.AppAdmission, bool, error) {
	if h.queued != nil {
		h.queued()
	}
	select {
	case h.slot <- struct{}{}:
		var once sync.Once
		release := func(end githubapp.AppCallEnd) {
			once.Do(func() {
				h.ended(end)
				<-h.slot
			})
		}
		if held := h.held(); held != nil {
			release(githubapp.AppCallEnd{})
			return githubapp.AppAdmission{}, true, held
		}
		return githubapp.AppAdmission{Release: release, LedgerHold: h.ledgerHeld}, true, err
	case <-free:
		return githubapp.AppAdmission{}, false, nil
	case <-ctx.Done():
		return githubapp.AppAdmission{}, true, errors.Join(err, fmt.Errorf("%w: wait for the App call in flight while the webhook redelivery bucket cannot be read or a limit's end may have come early: %w",
			githubapp.ErrAppCallNotAdmitted, context.Cause(ctx)))
	}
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

// serial answers whether the process's App calls go one at a time, past the end of a limit it
// carried, met or read, until GitHub answers one of them without a refusal, with the channel that
// closes as they go freely again (free). Where armed is true it answers true once such an end is
// set, whether or not it has come on the process's clock: the end in the rate limits, where another
// process may have put it, can come first (sending). An end that passed githubapp.AppEndHorizon ago
// or more is dropped, whether or not GitHub answered a call past it, and wakes the calls that wait
// for the slot for it alone: past the horizon the process's App calls go freely, as main's did.
func (h *listenerAppHolds) serial(armed bool) (bool, <-chan struct{}) {
	h.ends.Lock()
	defer h.ends.Unlock()
	now := h.now()
	if !h.serialAfter.IsZero() && !now.Before(h.serialAfter.Add(githubapp.AppEndHorizon)) {
		h.freeLocked()
	}
	if h.serialAfter.IsZero() {
		return false, nil
	}
	return armed || !now.Before(h.serialAfter), h.free
}

// freeLocked lets the process's App calls go freely again, and wakes every call that waits for the
// slot only because they went one at a time (free).
func (h *listenerAppHolds) freeLocked() {
	h.serialAfter = time.Time{}
	if h.free != nil {
		close(h.free)
		h.free = nil
	}
}

// holdLocked holds the process's App calls until now plus wait, which may have passed, and past
// it lets them go one at a time until GitHub answers one without a refusal; now is when the
// process learned of the limit.
func (h *listenerAppHolds) holdLocked(now time.Time, wait time.Duration) {
	end := now.Add(wait)
	h.armLocked(end)
	if end.After(h.heldUntil) {
		h.heldUntil, h.heldAt = end, now
	}
}

// armLocked lets the process's App calls past end go one at a time until GitHub answers one
// without a refusal.
func (h *listenerAppHolds) armLocked(end time.Time) {
	if h.serialAfter.IsZero() {
		h.free = make(chan struct{})
	}
	if h.serialAfter.IsZero() || end.After(h.serialAfter) {
		h.serialAfter = end
	}
}

// ledgerHeld takes an App hold a call of the process read in the rate limits: end, its end on
// their clock, which names it (zero where they name none), and wait, the wait until then, which
// the client counts from when its read began (githubapp.AppAdmission.LedgerHold), so the end comes
// no later than the one the rate limits measured on their clock. That end may come early: another
// process may have carried the hold and measured GitHub's wait on the sweep's clock. So it arms
// the end at once: from now each App call of the process takes the slot before it goes out
// (sending), and past the end read takes it too, until GitHub answers one without a refusal, as
// past the end of a limit this process carried. It does not hold the calls itself, since each reads
// the rate limits. A wait that is not positive is a hold that has ended, which the rate limits
// name after its end too, within githubapp.AppEndHorizon on their clock, with how long ago it ended
// (githubapp.LimitEnds): so the first App call of a process that never read the hold while it held
// still goes alone, and the end, armed where it came, lasts the horizon past it on the rate limits'
// clock and no longer (serial). It arms each end once (ledgerEnd): a later read of an
// end the process took, or of an earlier one, changes nothing, so the calls go freely again once
// GitHub has answered one past it, and a read whose answer comes late does not arm it again.
func (h *listenerAppHolds) ledgerHeld(end time.Time, wait time.Duration) {
	h.ends.Lock()
	defer h.ends.Unlock()
	if !end.IsZero() {
		if !end.After(h.ledgerEnd) {
			return
		}
		h.ledgerEnd = end
	}
	h.armLocked(h.now().Add(wait))
}

// carried takes an App limit a carry handed the process, held from now for its Wait (which may
// have run out already): it holds the process's App calls until then, and past it lets them go one
// at a time until GitHub answers one without a refusal, as the carry measured GitHub's wait on the
// sweep's clock, whose offset from this one it cannot know. A limit whose end on the sweep's clock
// is no later than one of its cause carried before (the bucket still owes it) changes nothing.
func (h *listenerAppHolds) carried(carried redeliver.CarriedAppHold) {
	h.ends.Lock()
	defer h.ends.Unlock()
	if !carried.Until.After(h.carriedUntil[carried.Primary]) {
		return
	}
	if h.carriedUntil == nil {
		h.carriedUntil = make(map[bool]time.Time)
	}
	h.carriedUntil[carried.Primary] = carried.Until
	h.holdLocked(h.now(), carried.Wait)
}

// ended takes how an App call that held the slot ended: a refusal holds every App call of the
// process for GitHub's wait from when its answer came (githubapp.AppCallEnd.RefusedAt), whether or
// not its record in the rate limits landed, and from then on lets them go one at a time until
// GitHub answers one without a refusal. An answer with no refusal past the end that made calls go
// one at a time lets them go freely again, and wakes every call that waits for the slot for that
// alone (free).
func (h *listenerAppHolds) ended(end githubapp.AppCallEnd) {
	h.ends.Lock()
	defer h.ends.Unlock()
	now := h.now()
	if end.Refused > 0 {
		at := now
		if !end.RefusedAt.IsZero() {
			at = now.Add(-time.Since(end.RefusedAt))
		}
		h.holdLocked(at, end.Refused)
		return
	}
	if !end.Answered || h.serialAfter.IsZero() || now.Before(h.serialAfter) {
		return
	}
	h.freeLocked()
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
// it, so a store that fails still holds them for the limit read. It answers errNATSNotConnected,
// errNoNATSClient or errNoRedeliveryBucket where it cannot read the bucket for those reasons.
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
	err = redeliver.CarryAppHolds(ctx, kv, h.hook, func(carried redeliver.CarriedAppHold) error {
		h.carried(carried)
		return recordAppHold(ctx, h.limits, carried.Primary, carried.Wait, carried.At, carried.Until, h.report)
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
