package supervisetest

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func WrittenMark(held supervise.Claim, stored bool, c supervise.Claim) time.Time {
	if !stored || (c.State == supervise.StateQueued && held.State != supervise.StateQueued) {
		return time.Time{}
	}
	return held.MessageMarkAt
}
