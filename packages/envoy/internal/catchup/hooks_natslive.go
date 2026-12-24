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
