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

// SetCopyTTL runs cfg's retention rule for session copies that live ttl in place of
// native.FanoutCopyTTL, with the rule's margins in the same ratio: at a TTL below those margins, the
// rule would take every missing predecessor for an expired one and report a retention gap on every
// read. The writer of the copies must give them the same TTL, and Settings.ReadBound must be well
// below it, since the rule counts the read's own time. SetHooks sets every point anew, so call it
// after SetHooks.
func SetCopyTTL(cfg *Config, ttl time.Duration) {
	cfg.hooks.retentionTTL, cfg.hooks.retentionMarginsScaled = ttl, true
}

// SetPinnedURLsForTest lets a natslive program put only the non-reconnecting storage connection
// behind a fault proxy, without redirecting the replica's other clients.
func SetPinnedURLsForTest(cfg *Config, urls []string) {
	cfg.hooks.pinnedURLs = slices.Clone(urls)
}
