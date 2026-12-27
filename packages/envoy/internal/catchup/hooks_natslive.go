//go:build natslive

package catchup

import (
	"context"
	"slices"
	"time"
)

// SetRecordWriting gives cfg's recordWriting point f, called before the function cfg holds there
// already, so a test outside this package holds a replica's conditional record writes
// (catchuptest.HoldRegistrationCommit). SetHooks sets every point anew, so call it after SetHooks.
func SetRecordWriting(cfg *Config, f func(ctx context.Context, subject string)) {
	held := cfg.hooks.recordWriting
	cfg.hooks.recordWriting = func(ctx context.Context, subject string) {
		f(ctx, subject)
		if held != nil {
			held(ctx, subject)
		}
	}
}

// SetSlotClock runs cfg's rate slots on clock in place of the process's monotonic clock, so a
// program outside a test binary steps a replica to its first covered slot (catchuptest.RateClock)
// rather than waiting for it in real time. SetHooks sets every point anew, so call it after SetHooks.
func SetSlotClock(cfg *Config, clock interface {
	Now() time.Duration
	After(d time.Duration) <-chan struct{}
}) {
	cfg.hooks.slotClock = clock
}

// SlotClockRateBound is the rate a clock given to SetSlotClock must stay below, relative to the
// process's clock: the bound on a slot read's or write's answer runs on the process's clock, and a
// faster slot clock would bring the next renewal due before that bound ends.
func SlotClockRateBound() float64 {
	return float64(slotRenewal) / float64(slotAnswerWait)
}

// SetPinnedURLsForTest lets a natslive program put only the non-reconnecting storage connection
// behind a fault proxy, without redirecting the replica's other clients.
func SetPinnedURLsForTest(cfg *Config, urls []string) {
	cfg.hooks.pinnedURLs = slices.Clone(urls)
}

// SetCollectionAges runs cfg's collection at ages, each zero field at R7's value, Every also as the
// time between the starts of the replica's own passes, so a natslive program outside this package
// collects keys at ages its rig reaches. SetHooks sets every point anew, so call it after SetHooks.
func SetCollectionAges(cfg *Config, ages CollectionAges) {
	cfg.hooks.collectionAges = ages
}

// SetCopyTTL runs cfg's retention rule for session copies that live ttl in place of
// native.FanoutCopyTTL, with the rule's margins in the same ratio: at a TTL below those margins, the
// rule would take every missing predecessor for an expired one and report a retention gap on every
// read. The writer of the copies must give them the same TTL, and Settings.ReadBound must be well
// below it, since the rule counts the read's own time. SetHooks sets every point anew, so call it
// after SetHooks.
func SetCopyTTL(cfg *Config, ttl time.Duration) {
	cfg.hooks.retentionTTL, cfg.hooks.retentionMarginsScaled = ttl, true
}

// SetHoldTimes runs cfg's context holds with ttl as the Nats-TTL of each hold put and delete
// marker, R7's 30 seconds, and renewal as the period of the holder's renewals and the retry
// interval of a request a hold refuses, R7's 10 seconds; each zero keeps R7's value. The server
// keeps a TTL in whole seconds, at least one. SetHooks sets every point anew, so call it after
// SetHooks.
func SetHoldTimes(cfg *Config, ttl, renewal time.Duration) {
	cfg.hooks.holdTTL, cfg.hooks.holdRenewal = ttl, renewal
}

// SetKeySightingTimes runs cfg's missing-key sightings with window as the time after a sighting at
// which its confirming read comes, and after a failed read at which it reads again, R2's 25
// seconds, and drop as the time after which an uncounted sighting that is no counted sighting's
// replacement is dropped, and between the reads of a held counted sighting, R2's 10 minutes; each
// zero keeps R2's value. SetHooks sets every point anew, so call it after SetHooks.
func SetKeySightingTimes(cfg *Config, window, drop time.Duration) {
	cfg.hooks.keyWindow, cfg.hooks.keyDrop = window, drop
}

// SetCollectionAttemptTimes runs cfg's collection with attempt as T_a, R7's 120 seconds, which
// bounds the attempt of a collection record and a held attempt; readAgain as the time after which
// a pass reads again the hold of a context it set aside, R7's 150 seconds; and bound as the time
// within which each held attempt and second read of one context ends, R7's 270 seconds; each zero
// keeps R7's value. SetHooks sets every point anew, so call it after SetHooks.
func SetCollectionAttemptTimes(cfg *Config, attempt, readAgain, bound time.Duration) {
	cfg.hooks.attemptLimit, cfg.hooks.readAgain, cfg.hooks.contextLimit = attempt, readAgain, bound
}

// SetRecordAttemptWait runs cfg's writes of envoy_context_records, of a predecessor's progress and
// of a dead-letter record with wait as the time each waits for the stream's acknowledgement, the
// 3 seconds of recordAttemptWait, zero for that, so a test runs that wait below its landing_wait.
// SetHooks sets every point anew, so call it after SetHooks.
func SetRecordAttemptWait(cfg *Config, wait time.Duration) {
	cfg.hooks.recordWait = wait
}

// SetTextRestoreAge runs cfg's changes with age as the age past which step 2 stores again each
// text, index key or part it relies on, the 24 hours of textRestoreAge, zero for that, so a test
// whose hours are seconds keeps that age between its skip window with S and its refresh age.
// SetHooks sets every point anew, so call it after SetHooks.
func SetTextRestoreAge(cfg *Config, age time.Duration) {
	cfg.hooks.textRestore = age
}

// SetStoredReadWaitBound runs cfg's stored and daemon reads with bound as the service's bound on
// a read's wait, the 30 seconds of native.StoredReadMaxWaitMs, zero for that, and New then holds
// Settings.RequestTime to at least bound plus landing_wait, so a test runs request_time below
// 30 seconds plus landing_wait, which ReadSettings refuses. SetHooks sets every point anew, so
// call it after SetHooks.
func SetStoredReadWaitBound(cfg *Config, bound time.Duration) {
	cfg.hooks.readWaitBound = bound
}

// SetDrainPastRequestTime makes New hold cfg's Settings.DrainLimit to at least request_time plus
// past, in place of R3's 5 seconds, zero for that, so a test runs a drain limit less than
// 5 seconds past its request_time, which ReadSettings refuses. SetHooks sets every point anew, so
// call it after SetHooks.
func SetDrainPastRequestTime(cfg *Config, past time.Duration) {
	cfg.hooks.drainPast = past
}

// SetAnswerMinute runs cfg's queued requests with minute as the time after a run's reads end
// within which its replica publishes the run's answer or gives it up, R1's one minute, zero for
// that. The start rule on R keeps the minute. SetHooks sets every point anew, so call it after
// SetHooks.
func SetAnswerMinute(cfg *Config, minute time.Duration) {
	cfg.hooks.answerMinute = minute
}

// SetStoredReadReadsBound runs cfg's stored and daemon reads with bound as the time after a
// read's wait ends within which its reads of the store end, R3's 30 seconds, zero for that.
// SetHooks sets every point anew, so call it after SetHooks.
func SetStoredReadReadsBound(cfg *Config, bound time.Duration) {
	cfg.hooks.readsBound = bound
}

// SetSlotPingWait runs cfg's rate slots with wait as the time within which a replica counts the
// instances that answer its ping of the service, R3's 1 second, zero for that, so a test whose run
// pings many times waits less real time at each ping. SetHooks sets every point anew, so call it
// after SetHooks.
func SetSlotPingWait(cfg *Config, wait time.Duration) {
	cfg.hooks.slotPingWait = wait
}

// SetConfirmReadSlack runs cfg's confirmation writer with readEvery as the longest time between its
// reads of the newest record, 10 seconds, and retry as the wait before its next try while a record
// is to be stored, 1 second; each zero keeps its value. The bounds of case (u) run L + M plus their
// sum and plus retry. SetHooks sets every point anew, so call it after SetHooks.
func SetConfirmReadSlack(cfg *Config, readEvery, retry time.Duration) {
	cfg.hooks.confirmReadEvery, cfg.hooks.confirmRetry = readEvery, retry
}

// SetPeerSampleEvery runs cfg's reads of ENVOY_NOTIFICATIONS' peer activity, which set
// envoy_catchup_notifications_peer_inactive_seconds, every every in place of 30 seconds, zero for
// that, so a test sees the gauge follow a stopped peer within seconds. SetHooks sets every point
// anew, so call it after SetHooks.
func SetPeerSampleEvery(cfg *Config, every time.Duration) {
	cfg.hooks.peerSampleEvery = every
}

// SetServedRefusal has cfg's stores of the served marker fail with the error f returns, nil for
// none, and leaves every other write alone, so a replica that may not yet serve could still commit
// a context. SetHooks sets every point anew, so call it after SetHooks.
func SetServedRefusal(cfg *Config, f func() error) {
	held := cfg.hooks.conditionalWrite
	cfg.hooks.conditionalWrite = func(ctx context.Context, kind writeKind, subject string, expected uint64) error {
		if held != nil {
			if err := held(ctx, kind, subject, expected); err != nil {
				return err
			}
		}
		if kind == kindServed {
			return f()
		}
		return nil
	}
}
