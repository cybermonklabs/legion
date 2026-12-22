package supervisetest

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// WrittenMark is the message mark a claim's row holds after a write of c over held, the row it
// held before (stored false where it held none), by the store's rule (store.PutClaim): the write
// never sets the mark from c, ends it on the move into queued from another state, and keeps the
// row's otherwise. A fake whose claim write stores c as it is sent answers supervise.Store's
// AdmitClaim with it, as the store answers its row's mark (store.AdmitClaim):
// `c.MessageMarkAt = supervisetest.WrittenMark(held, stored, c)` before it writes c.
func WrittenMark(held supervise.Claim, stored bool, c supervise.Claim) time.Time {
	if !stored || (c.State == supervise.StateQueued && held.State != supervise.StateQueued) {
		return time.Time{}
	}
	return held.MessageMarkAt
}
