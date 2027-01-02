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
		record, err := recordAppHold(ctx, c.limits, carried, c.report)
		return record.end, err
	}, c.report != nil); err != nil {
		return redeliver.Hold{}, err
	}
	return held, nil
}

// listenerAppHolds holds the App calls of a Dispatch process for an App limit the listener's
// webhook redelivery sweep met and still owes Dispatch in its bucket (redeliver.CarryAppHolds).
// Main's Dispatch ran the sweep and wrote such a limit to the rate limits before the sweep's
// refusal returned, so its other App calls held at once; here the sweep forwards it over NATS, and
// while that forward fails the limit waits in the bucket. The process watches the bucket's hold
// (watchHold): as each revision of it comes, the watch carries what it owes into the ends the
// process keeps (carried) and into the GitHub rate limits, as the forward and the carry store it
// (recordAppHold). An App call reads only those ends (read), with no NATS read on the call path.
// The client reads the rate limits after the App holds (githubapp.WithAppHolds), and a carry
// commits a limit to them before it clears it from the bucket, so a limit another process carries
// between the two reads holds the call. The limit that leaves (F4b), on Dispatch's App JWT: an
// App-JWT call sent in the watch's delivery lag after the sweep's write goes out, as main's call
// sent between its sweep's refusal and its PostgreSQL commit did; while the watch is not current,
// calls go blind (A1). The lag is under holdWatchCurrent (5 s): the watch admits a call that its
// ends do not hold only within 5 s of a beat that asked the stream's leader before the write
// (confirmLocked). A carried limit with a stated end holds until it, plus a second, on the
// database's clock, and the limit that leaves is B2 (redeliver.AppHoldEnd); one with no stated end
// holds for GitHub's wait less its age in the bucket, and the limit that leaves is F1
// (redeliver.CarriedAppHold.Wait).
//
// It also keeps the end of each App limit the process met or carried (held), and holds every App
// call of the process until then, whether or not the limit's record in the rate limits landed: a
// carried limit until its end on the database's clock (carried, recorded), and a refusal GitHub
// answered any App call of the process with for GitHub's wait from when the answer came (refused,
// refusedBlind), before the client records it in the rate limits, which may be slow or fail. Each
// end runs on the process's monotonic clock from a moment the process read, so no offset of the
// process's wall clock from the database's or GitHub's moves it; only a carried limit whose record
// has not landed holds until its end read on the process's wall clock (carriedLimit).
//
// The watch is current (current) while the ends the process keeps hold every limit that the
// hold's newest revision owes: a beat every holdWatchBeat (2 s) asks the stream's leader for that
// revision, and the watch is current for holdWatchCurrent from when a beat asked whose revision the
// process had carried. It is not current before its first such beat, from a disconnect of NATS,
// past holdWatchCurrent with no such beat, and while a carry cannot read what the hold owes; it
// never is with no NATS client or no bucket. While it is not current, the process lets its App
// calls go out one at a time (blind): each waits until GitHub has answered every trip of the call
// ahead of it and the App holds have taken any limit in that answer (refusedBlind), before it
// reads them (githubapp.AppHolds), so a refusal the call ahead met holds it. The wait has no
// deadline of its own: it lasts until the call ahead releases the slot, which the client does as
// GitHub answers, before it records a limit, and by that call's own deadline even while it hangs,
// or until the caller ends, and then the call is not sent (githubapp.ErrAppCallNotAdmitted), as
// main's call ended with its caller. The limit that leaves (A1): while Dispatch's view of the
// bucket is not current (no watch, no connection, a carry that could not read, or no beat
// confirmation within 5 s), its App-JWT calls go one at a time per process; a call waits at most
// until the call ahead of it is answered, and a caller whose remaining deadline is shorter than
// that wait plus GitHub's answer time can fail where main's would succeed; at most 1 refused
// App-JWT request per process per GitHub-stated wait: a refusal holds the process from GitHub's
// answer, on its monotonic clock, for GitHub's stated end less its Date, plus 1 s, which ends up to
// 2 s plus the answer's transit after GitHub's end, where main's hold on a correct clock ended at
// it; with no Date, for the wait on the reader's clock, as main's. While the watch is current, App
// calls go out together, as main's did.
type listenerAppHolds struct {
	open   func(context.Context) (bus.KeyValue, error)
	limits *ratelimit.Store
	hook   string
	report func(limitstate.Limit)
	// slot holds the one App call of this process that may be in flight while the watch of the
	// hold is not current.
	slot chan struct{}
	// now is the process's clock for the ends it keeps; time.Now outside tests. Each end is a
	// reading of it plus a wait no clock offset changes, but a carried limit's before its record
	// lands (carriedLimit).
	now func() time.Time
	// queued, where set, is called as an App call begins to wait for the slot; nil outside tests.
	queued func()

	mu     sync.Mutex
	kv     bus.KeyValue
	opened bool

	// view guards what the watch of the hold knows (watchHold); only the watch writes it, but a
	// disconnect of NATS (lapse).
	view sync.Mutex
	// applied is the newest revision of the hold the watch delivered whose App limits the process
	// has carried into the ends it keeps (carried); zero before the watch delivers one.
	applied uint64
	// due is a revision whose carry did not finish, which the next beat carries again; zero where
	// none is due.
	due uint64
	// unread is set while the last carry could not read what the hold owes
	// (redeliver.ErrOwedAppHoldsUnread).
	unread bool
	// confirmed is when the last beat that confirmed the watch was sent, on the process's
	// monotonic clock; zero while the watch is not current.
	confirmed time.Time
	// waiting is a beat's answer that waits for the watch to deliver the revision the stream's
	// leader answered, zero where none waits; lapses counts the lapses of the watch, so that a
	// beat sent before one confirms nothing.
	waiting beatAnswer
	lapses  uint64

	ends sync.Mutex
	// heldUntil is the latest end of a refusal GitHub answered an App call of the process with, or
	// of a carried limit a later one of its cause replaced; heldAt is when the process learned it.
	// Every App call of the process is held until heldUntil, and until each end in carriedUntil.
	heldUntil, heldAt time.Time
	// carriedUntil is, for each cause (primary or not), the latest limit a carry handed the
	// process, so that a limit the bucket still owes, carried again, holds no longer.
	carriedUntil map[bool]carriedLimit
	// recordedUntil is, for each cause, the latest end on the sweep's clock of a carried limit the
	// process recorded in the rate limits, so that a limit the bucket still owes is recorded once.
	recordedUntil map[bool]time.Time
	// owner is the generation of the App call that holds the slot, zero where none does, and taken
	// the last generation handed out, so that a release frees the slot only for the call that
	// took it (release).
	owner, taken uint64
}

// carriedLimit is a limit a carry handed the process (listenerAppHolds.carriedUntil): until, its
// end on the sweep's clock, which names it; end, the end the process holds it until; at, when the
// process learned it. Once the process recorded it in the rate limits, end is when that record
// began on the process's clock plus the wait the database had left on the limit as it wrote it
// (recorded), so the process holds it as the database does, at most the record's own time
// earlier, when the record has committed and the rate limits hold the call. Until then, or where
// the record failed, end is the limit's End read on the process's clock, or its Wait from when
// the process read it (carried).
type carriedLimit struct{ until, end, at time.Time }

// newListenerAppHolds answers the App holds of githubapp.WithAppHolds for the listener's sweep of
// hook, over natsClient and limits, and watches the hook's hold for as long as ctx lasts (watch);
// nil where limits is nil, which holds nothing, as a client with no shared limits reads none. With
// no natsClient it cannot watch the bucket, so every App call goes out blind. A process builds one
// and gives it to each of its App clients, so that its blind calls go out one at a time.
func newListenerAppHolds(ctx context.Context, natsClient *bus.Client, limits *ratelimit.Store, hook string,
	report func(limitstate.Limit)) githubapp.AppHolds {
	holds := newProcessAppHolds(natsClient, limits, hook, report)
	if holds == nil {
		return nil
	}
	holds.watch(ctx)
	return holds.read
}

// newProcessAppHolds is newListenerAppHolds's App holds before they watch the hold; nil where
// limits is nil. A disconnect of natsClient makes the watch not current (lapse).
func newProcessAppHolds(natsClient *bus.Client, limits *ratelimit.Store, hook string, report func(limitstate.Limit)) *listenerAppHolds {
	if limits == nil {
		return nil
	}
	var open func(context.Context) (bus.KeyValue, error)
	if natsClient != nil {
		open = openRedeliveryBucket(natsClient)
	}
	holds := newBucketAppHolds(open, limits, hook, report)
	if natsClient != nil {
		natsClient.AddDisconnectHook(holds.lapse)
	}
	return holds
}

// errNoRedeliveryBucket is the watch of a process that finds no bucket there; the watch logs it
// as it logs errNATSNotConnected, at Info.
var errNoRedeliveryBucket = errors.New("no webhook redelivery bucket")

func newBucketAppHolds(open func(context.Context) (bus.KeyValue, error), limits *ratelimit.Store, hook string, report func(limitstate.Limit)) *listenerAppHolds {
	return &listenerAppHolds{open: open, limits: limits, hook: hook, report: report, slot: make(chan struct{}, 1), now: time.Now}
}

// read answers a hold (*githubapp.RateLimitError, Held) until the latest end of an App limit the
// process met or carried, from what the process keeps, with no read of NATS or of the bucket. Past
// it, where the watch of the hold is current, it admits the call with no slot; where it is not, it
// waits for the slot as long as ctx allows (take). It reads whether the watch is current before it
// reads the ends, so a limit the watch carries between the two holds the call. Each admission
// takes a refusal GitHub answers the call with (refused, or refusedBlind where it takes the slot).
func (h *listenerAppHolds) read(ctx context.Context) (githubapp.AppAdmission, error) {
	current := h.current()
	if held := h.held(); held != nil {
		return githubapp.AppAdmission{}, held
	}
	if current {
		return githubapp.AppAdmission{Refused: h.refused}, nil
	}
	return h.take(ctx)
}

// take waits, as long as ctx allows, until no other App call of the process holds the slot, and
// answers the release of the slot, or the hold of a limit the process met or carried meanwhile;
// where ctx ends first, it answers githubapp.ErrAppCallNotAdmitted and no slot.
func (h *listenerAppHolds) take(ctx context.Context) (githubapp.AppAdmission, error) {
	if h.queued != nil {
		h.queued()
	}
	select {
	case h.slot <- struct{}{}:
	case <-ctx.Done():
		return githubapp.AppAdmission{}, fmt.Errorf("%w: wait for the App call in flight while the watch of the webhook redelivery hold is not current: %w",
			githubapp.ErrAppCallNotAdmitted, context.Cause(ctx))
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
	return githubapp.AppAdmission{Release: release, Refused: h.refusedBlind}, nil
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
	end, at := h.heldUntil, h.heldAt
	for _, primary := range []bool{true, false} {
		if carried := h.carriedUntil[primary]; carried.end.After(end) {
			end, at = carried.end, carried.at
		}
	}
	if wait := end.Sub(h.now()); wait > 0 {
		return &githubapp.RateLimitError{Wait: wait, Scope: githubapp.AppScope, Held: true, Recorded: at}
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
// (githubapp.AppAdmission.Refused), while the watch of the hold is current: it holds every App call
// of the process for GitHub's wait from then, read as main read it (Wait), whether or not the
// refusal's record in the rate limits lands, and however long it takes.
func (h *listenerAppHolds) refused(limited *githubapp.RateLimitError) {
	h.refusedFor(limited.Wait)
}

// refusedBlind is refused for an App call that took the slot (take), while the watch of the hold is
// not current, where its hold is what holds the call queued behind it (A1). It holds for GitHub's
// wait as GitHub's own clock reads it, the end GitHub stated less GitHub's Date, plus
// redeliver.StatedEndMargin for the Date's whole second, from when the answer came, so a process
// whose clock is ahead of GitHub's sends no App call before GitHub's end. An answer with no Date
// holds for Wait, as refused does.
func (h *listenerAppHolds) refusedBlind(limited *githubapp.RateLimitError) {
	wait := limited.Wait
	if !limited.Date.IsZero() && !limited.Stated.IsZero() {
		wait = limited.Stated.Sub(limited.Date) + redeliver.StatedEndMargin
	}
	h.refusedFor(wait)
}

// refusedFor holds every App call of the process for wait from now, on the process's monotonic
// clock.
func (h *listenerAppHolds) refusedFor(wait time.Duration) {
	h.ends.Lock()
	defer h.ends.Unlock()
	now := h.now()
	h.holdLocked(now, now.Add(wait))
}

// carried takes an App limit a carry handed the process, and answers whether the process recorded
// it in the rate limits already. Until the process records it (recorded), it holds the process's
// App calls until the limit's End read on the process's clock, or, where GitHub stated no end, for
// its Wait from when the process first read it; a limit the bucket still owes, carried again,
// holds no longer than the first time, and a limit that has ended holds nothing. A later limit of
// the cause replaces the one before, whose end the process still holds.
func (h *listenerAppHolds) carried(carried redeliver.CarriedAppHold) bool {
	h.ends.Lock()
	defer h.ends.Unlock()
	if seen := h.carriedUntil[carried.Primary]; carried.Until.After(seen.until) {
		now := h.now()
		end := now.Add(carried.Wait)
		if !carried.End.IsZero() {
			end = now.Add(carried.End.Sub(now))
		}
		if h.carriedUntil == nil {
			h.carriedUntil = make(map[bool]carriedLimit)
		}
		h.holdLocked(seen.at, seen.end)
		h.carriedUntil[carried.Primary] = carriedLimit{until: carried.Until, end: end, at: now}
	}
	return !carried.Until.After(h.recordedUntil[carried.Primary])
}

// recorded notes that the process recorded the carried limit in the rate limits (carried), in a
// record that began at start on the process's clock and found left of the limit's wait at the
// database's now() (appHoldRecord). The process then holds the limit from start for left, on its
// monotonic clock, as the database holds it from its own now(), whatever the process's wall clock
// reads; where a later limit of the cause replaced it meanwhile, it holds as carried left it.
func (h *listenerAppHolds) recorded(carried redeliver.CarriedAppHold, start time.Time, left time.Duration) {
	h.ends.Lock()
	defer h.ends.Unlock()
	if seen, ok := h.carriedUntil[carried.Primary]; ok && seen.until.Equal(carried.Until) {
		seen.end = start.Add(left)
		h.carriedUntil[carried.Primary] = seen
	}
	if carried.Until.After(h.recordedUntil[carried.Primary]) {
		if h.recordedUntil == nil {
			h.recordedUntil = make(map[bool]time.Time)
		}
		h.recordedUntil[carried.Primary] = carried.Until
	}
}

func (h *listenerAppHolds) bucket(ctx context.Context) (bus.KeyValue, error) {
	if h.open == nil {
		return bus.KeyValue{}, errors.New("this process has no NATS client")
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

// The watch of the hold (listenerAppHolds.watchHold).
const (
	// holdWatchBeat is how often the watch asks the stream's leader for the hold's newest revision,
	// within githubapp.AppHoldsTimeout, to confirm that it is current (beat).
	holdWatchBeat = 2 * time.Second
	// holdWatchCurrent is how long the watch stays current from when a beat that confirmed it
	// asked: N of the limit F4b. A call the watch admits while it lacks a limit the sweep wrote is
	// admitted less than holdWatchCurrent after that write (confirmLocked).
	holdWatchCurrent = 5 * time.Second
	// holdWatchRetry is how long the watch waits to watch the hold again after a watch that was
	// current ends (watchHold); the wait doubles up to holdCarryInterval while the watch fails, and
	// is holdCarryInterval where no bucket is there, as the carry's, so that a process with no
	// listener's sweep asks NATS for the bucket twice a minute.
	holdWatchRetry = time.Second
	// holdWatchCarryBound bounds the carry the watch makes for one revision of the hold: its read of
	// the hold, its probe of the NATS server's clock, its records and its clear.
	holdWatchCarryBound = 10 * time.Second
)

// beatAnswer is what a beat of the watch found (listenerAppHolds.beat): sent, when it asked, on
// the process's monotonic clock; newest, the hold's newest revision the stream's leader answered;
// lapses, the watch's lapses when it asked.
type beatAnswer struct {
	sent   time.Time
	newest uint64
	lapses uint64
}

// current reports whether the watch of the hold is current: the last carry read what the hold
// owes, and a beat that asked within holdWatchCurrent found that the process had carried every
// revision of the hold the stream's leader held then (confirmLocked).
func (h *listenerAppHolds) current() bool {
	h.view.Lock()
	defer h.view.Unlock()
	return !h.unread && !h.confirmed.IsZero() && time.Since(h.confirmed) <= holdWatchCurrent
}

// lapse makes the watch not current until a beat that asks after it confirms it. A disconnect of
// NATS runs it; so does the end of each watch, and a carry that cannot read what the hold owes.
func (h *listenerAppHolds) lapse() {
	h.view.Lock()
	defer h.view.Unlock()
	h.lapseLocked()
}

func (h *listenerAppHolds) lapseLocked() {
	h.confirmed, h.waiting = time.Time{}, beatAnswer{}
	h.lapses++
}

// confirmLocked confirms the watch current from when answer asked, where the process has carried
// every revision of the hold up to the one the leader answered, the last carry read what the hold
// owes, and no lapse came after answer asked. A limit the sweep writes after the leader answered
// has a later revision, so a call the watch admits while it lacks that limit is admitted less than
// holdWatchCurrent after the write.
func (h *listenerAppHolds) confirmLocked(answer beatAnswer) bool {
	if answer.sent.IsZero() || answer.newest > h.applied || h.unread || answer.lapses != h.lapses {
		return false
	}
	if answer.sent.After(h.confirmed) {
		h.confirmed = answer.sent
	}
	return true
}

// watch starts the watch of the hold (watchHold) for as long as ctx lasts, where the process has a
// NATS client; with none, the watch is never current and every App call goes out blind.
func (h *listenerAppHolds) watch(ctx context.Context) {
	if h.open != nil {
		go h.watchHold(ctx)
	}
}

// watchHold watches the hold until ctx ends (watchOnce), and watches it again after each watch
// ends: holdWatchRetry after a watch that was current, twice the last wait after one that was not,
// up to holdCarryInterval, and holdCarryInterval where no bucket is there. Between, the watch is
// not current. It logs the first end of a run of them, and the confirmation that ends the run.
func (h *listenerAppHolds) watchHold(ctx context.Context) {
	failing := false
	retry := holdWatchRetry
	recovered := func() {
		retry = holdWatchRetry
		if failing {
			failing = false
			slog.Info("dispatch: the watch of the webhook redelivery hold is current again", "hook", h.hook)
		}
	}
	for {
		err := h.watchOnce(ctx, recovered)
		h.view.Lock()
		h.applied, h.due, h.unread = 0, 0, false
		h.lapseLocked()
		h.view.Unlock()
		if ctx.Err() != nil {
			return
		}
		if !failing {
			failing = true
			level := slog.LevelWarn
			if errors.Is(err, errNATSNotConnected) || errors.Is(err, errNoRedeliveryBucket) {
				level = slog.LevelInfo
			}
			slog.Log(ctx, level, "dispatch: the watch of the webhook redelivery hold ended; App calls go out one at a time until it is current again",
				"hook", h.hook, "error", err)
		}
		wait := retry
		if errors.Is(err, errNoRedeliveryBucket) {
			wait = holdCarryInterval
		}
		retry = min(2*retry, holdCarryInterval)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// watchOnce watches the hold's key: it applies each revision the watch delivers (apply), and
// asks the stream's leader for the hold's newest revision (beat) at the end of the hold's first
// values and every holdWatchBeat. It answers why the watch ended.
func (h *listenerAppHolds) watchOnce(ctx context.Context, recovered func()) error {
	kv, err := h.bucket(ctx)
	switch {
	case bus.BucketMissing(err):
		return fmt.Errorf("%w: %w", errNoRedeliveryBucket, err)
	case err != nil:
		return fmt.Errorf("open the webhook redelivery bucket: %w", err)
	}
	key := redeliver.HoldKey(h.hook)
	run, stop := context.WithCancel(ctx)
	defer stop()
	watcher, err := kv.WatchKeys(run, key)
	if err != nil {
		h.forget()
		return fmt.Errorf("watch the webhook redelivery hold: %w", err)
	}
	defer func() {
		stop()
		go func() {
			_ = watcher.Stop()
			bus.DrainWatcher(watcher)
		}()
	}()
	beats := time.NewTicker(holdWatchBeat)
	defer beats.Stop()
	updates := watcher.Updates()
	for {
		var confirmed bool
		var ended error
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case entry, open := <-updates:
			switch {
			case !open:
				ended = errors.New("the watch of the webhook redelivery hold ended")
			case entry == nil:
				// The end of the hold's first values: confirm now, not a beat later.
				confirmed, ended = h.beat(ctx, kv, key)
			default:
				confirmed = h.apply(ctx, kv, entry.Revision(), redeliver.OwesAppHolds(entry))
			}
		case <-beats.C:
			confirmed, ended = h.beat(ctx, kv, key)
		}
		if ended != nil {
			h.forget()
			return ended
		}
		if confirmed {
			recovered()
		}
	}
}

// apply carries what a revision of the hold owes into the ends the process keeps and into the rate
// limits (carryWith), within holdWatchCarryBound, where it owes an App limit, and notes the
// revision applied. A carry that could not read what the hold owes makes the watch not current
// until a later carry reads it. One that read it and failed to store or clear a limit leaves the
// revision due, for the next beat to carry again, while the process holds its calls for each limit
// it read (carried). It answers whether a beat's answer that waited for the revision (waiting)
// confirmed the watch current.
func (h *listenerAppHolds) apply(ctx context.Context, kv bus.KeyValue, revision uint64, owes bool) bool {
	var err error
	if owes {
		carryCtx, cancel := context.WithTimeout(ctx, holdWatchCarryBound)
		err = h.carryWith(carryCtx, kv)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("dispatch: the App limit the webhook redelivery sweep owes Dispatch was not carried; the next beat carries it again",
				"hook", h.hook, "revision", revision, "error", err)
		}
	}
	h.view.Lock()
	defer h.view.Unlock()
	if errors.Is(err, redeliver.ErrOwedAppHoldsUnread) {
		h.unread, h.due = true, revision
		h.lapseLocked()
		return false
	}
	h.applied, h.unread, h.due = max(h.applied, revision), false, 0
	if err != nil {
		h.due = revision
	}
	if h.confirmLocked(h.waiting) {
		h.waiting = beatAnswer{}
		return true
	}
	return false
}

// beat carries again a revision whose carry did not finish (due), then asks the stream's leader
// for the hold's newest revision within githubapp.AppHoldsTimeout, and confirms the watch current
// from when it asked where the process has carried that revision (confirmLocked); where it has not
// yet, the answer waits for the watch to deliver it (apply). A failed ask confirms nothing, so the
// watch lapses holdWatchCurrent after its last confirmation. It answers an error where the leader's
// newest revision is older than one the watch delivered: the stream was made again, or the hold
// expired, so the hold is watched again.
func (h *listenerAppHolds) beat(ctx context.Context, kv bus.KeyValue, key string) (bool, error) {
	h.view.Lock()
	due := h.due
	h.view.Unlock()
	if due != 0 {
		h.apply(ctx, kv, due, true)
	}
	h.view.Lock()
	answer := beatAnswer{lapses: h.lapses}
	h.view.Unlock()
	answer.sent = time.Now()
	askCtx, cancel := context.WithTimeout(ctx, githubapp.AppHoldsTimeout)
	newest, err := kv.LastRevisionFromLeader(askCtx, key)
	cancel()
	if err != nil {
		return false, nil
	}
	answer.newest = newest
	h.view.Lock()
	defer h.view.Unlock()
	if newest < h.applied {
		return false, fmt.Errorf("the stream's leader holds revision %d of the webhook redelivery hold, before revision %d the watch delivered",
			newest, h.applied)
	}
	if h.confirmLocked(answer) {
		h.waiting = beatAnswer{}
		return true, nil
	}
	if newest > h.applied {
		h.waiting = answer
	}
	return false, nil
}

// carryWith carries what the hold in kv owes into the ends the process keeps and into the rate
// limits, and clears it where it reports it (h.report). It holds the process's App calls for each
// limit it read (carried) before it stores it, so a store that fails still holds them for the limit
// read, then holds them as the database holds the limit it recorded (recorded), and stores a limit
// it recorded before no more. An error that wraps redeliver.ErrOwedAppHoldsUnread says it read no
// limit.
func (h *listenerAppHolds) carryWith(ctx context.Context, kv bus.KeyValue) error {
	err := redeliver.CarryAppHolds(ctx, kv, h.hook, func(carried redeliver.CarriedAppHold) (time.Time, error) {
		if h.carried(carried) {
			return time.Time{}, nil
		}
		start := h.now()
		record, err := recordAppHold(ctx, h.limits, carried, h.report)
		if err != nil {
			return time.Time{}, err
		}
		h.recorded(carried, start, record.left)
		return record.end, nil
	}, h.report != nil)
	if err != nil {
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
