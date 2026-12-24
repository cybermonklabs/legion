package embedqueue

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ShortenCoverageBoundForTest(timeout time.Duration) (restore func()) {
	healthy := coverageStatementTimeout
	coverageStatementTimeout = store.StatementTimeout(timeout)
	return func() { coverageStatementTimeout = healthy }
}

func ShortenCoverageFillTimeoutForTest(timeout time.Duration) {
	coverageFillTimeout = timeout
}

func ShortenCoverageBackoffForTest(d time.Duration) {
	coverageFirstBackoff = d
}

func FailCoverageFillsForTest(failures int) {
	coverageFillFailures.Store(int64(failures))
}

func (d Deps) PaceIntervalForTest() time.Duration {
	if d.pace == nil {
		return 0
	}
	return d.pace.Interval()
}
