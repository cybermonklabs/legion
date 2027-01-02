package wirekit

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/internal/metrics"
)

// TreeLockSeries counts what the issue-tree locks of the server's writes cost.
type TreeLockSeries struct {
	RoundsRepeated, Conflicts *metrics.FixedCounter
	Trees                     *metrics.FixedHistogram
}

// WriteConflictRefusal is the refusal of a write that lost to another one, whose caller can send it
// again as it is. message says what ended the write and what it left stored.
func WriteConflictRefusal(message string) *apicode.Refused {
	refusal := Errorf(apicode.WriteConflict, "%s", message)
	refusal.RetryAfter = 1
	return refusal
}
