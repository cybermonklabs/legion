//go:build testhooks

package cistore

import (
	"cmp"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

type storeTestHooks struct {
	casHook         func(key string)
	queueHook       func(key string)
	summaryObserver SummaryObserver
	recordBound     int
}

type SummaryObserver interface {
	SummaryScheduled(key string, revision uint64, reason string)
	SummaryPassEnded()
}

// WithSummaryObserver observes the summary loop's natural scheduling decisions and completed
// passes. It does not request or reschedule passes; nil leaves the loop unobserved.
func WithSummaryObserver(observer SummaryObserver) Option {
	return func(o *openOpts) { o.summaryObserver = observer }
}

// WithRecordBound sets the byte bound of each head's record that the store writes, in place of
// maxRecordBytes, so a test can take a head past its bound with a shorter record, which each write
// and each read decodes whole. A bound of zero or less keeps maxRecordBytes.
func WithRecordBound(n int) Option {
	return func(o *openOpts) { o.recordBound = max(n, 0) }
}

func (h *storeTestHooks) recordLimit(limit int) int {
	return cmp.Or(h.recordBound, limit)
}

// WithWriterBucketWrap has OpenWriter hand the bucket handle it opens to wrap and keep what wrap
// returns, so every call of the writer and each watch a listing of it makes (VerifyWatch,
// ReadWatch) goes through that handle.
func WithWriterBucketWrap(wrap func(bus.KeyValue) bus.KeyValue) WriterOption {
	return func(o *writerOpts) { o.bucketWrap = bus.KeyValueWrapForTest(wrap) }
}

func (h *storeTestHooks) beforeSwap(key string) {
	if h.casHook != nil {
		h.casHook(key)
	}
}

func (h *storeTestHooks) queueChanged(key string) {
	if h.queueHook != nil {
		h.queueHook(key)
	}
}

func (h *storeTestHooks) summaryScheduled(key string, revision uint64, reason scheduleReason) {
	if h.summaryObserver != nil {
		h.summaryObserver.SummaryScheduled(key, revision, reason.String())
	}
}

func (h *storeTestHooks) summaryPassEnded() {
	if h.summaryObserver != nil {
		h.summaryObserver.SummaryPassEnded()
	}
}

type revisionsTestHooks struct {
	attaching func()
	watching  func(from uint64)
	ended     func(err error)
}

func (h *revisionsTestHooks) beforeAttach() {
	if h.attaching != nil {
		h.attaching()
	}
}

func (h *revisionsTestHooks) beforeWatch(from uint64) {
	if h.watching != nil {
		h.watching(from)
	}
}

func (h *revisionsTestHooks) afterWatch(err error) {
	if h.ended != nil {
		h.ended(err)
	}
}

func (r scheduleReason) String() string {
	switch r {
	case reasonIdle:
		return "idle"
	case reasonRetry:
		return "retry"
	case reasonNotReady:
		return "not-ready"
	case reasonDebounce:
		return "debounce"
	case reasonHeld:
		return "held"
	case reasonStuck:
		return "stuck"
	case reasonClaim:
		return "claim"
	case reasonVerify:
		return "verify"
	case reasonAttempt:
		return "attempt"
	}
	return "unknown"
}
