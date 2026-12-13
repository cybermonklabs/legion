package censusstate

import (
	"time"

	envoyclock "github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// withNow sets the store's clock for kvchunk's write bound and grace and for the markers' grace, so
// a test moves past a grace without waiting it out. No deployment sets it.
func withNow(now func() time.Time) Option {
	return func(o *options) { o.now = now }
}

// withTimers sets the clock the repair's waits and the periodic passes' ticks run on, so a test
// fires them itself. No deployment sets it.
func withTimers(clock envoyclock.Clock) Option {
	return func(o *options) { o.clock = clock }
}

// withRetry shortens the repair's waits, which a test would otherwise spend waiting.
func withRetry(first, most time.Duration) Option {
	return func(o *options) { o.retryFirst, o.retryMax = first, most }
}

// withWatch adds options to the watcher's: a hook that holds a read, or a short scan bound.
func withWatch(added ...kvwatch.Option) Option {
	return func(o *options) { o.watchOptions = append(o.watchOptions, added...) }
}

// withChunkBarrierWait bounds the collection's wait for the copy to catch up with its bucket, so a
// test of a lagging copy is answered in that bound rather than kvchunk.WriteBound.
func withChunkBarrierWait(d time.Duration) Option {
	return func(o *options) { o.chunkBarrierWait = d }
}
