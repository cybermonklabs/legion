//go:build natslive

package catchup_test

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
)

// A replica whose copies live a shorter TTL (SetCopyTTL) keeps the retention rule's order at it. A
// read of a quiet context reports no retention gap. A session predecessor that is missing 2 seconds
// before its named time plus the TTL may still be live, so the read answers unavailable and counts
// a persisting miss; one missing past that time is told as a retention gap at the copy that names it.
func TestAShorterCopyTTLKeepsTheRetentionRulesOrder(t *testing.T) {
	const ttl = 165 * time.Second
	var serverTime atomic.Pointer[time.Time]
	lr := newLinkRig(t, replicaConfig{
		hooks: catchup.Hooks{EvidenceStatus: func(_ context.Context, _ string, status bus.StreamStatus) (bus.StreamStatus, error) {
			if at := serverTime.Load(); at != nil {
				status.ServerTime = *at
			}
			return status, nil
		}},
		configure: func(c *catchup.Config) { catchup.SetCopyTTL(c, ttl) },
		env:       []string{catchup.ReadBoundSetting + "=20s"},
	})
	lc := lr.context(rigSession)
	first := lc.copy(nil)
	quiet := lc.own(0)
	quiet.delivered(t, "a read of the quiet context", []uint64{first})
	quiet.noGap(t, "a read of the quiet context")

	removed := lc.copy(lr.r.named(first))
	predecessor := lr.r.named(removed)
	last := lc.copy(predecessor)
	lr.remove(removed)
	expires := time.UnixMilli(predecessor.UnixMs).Add(ttl)
	soon, past := expires.Add(-2*time.Second), expires.Add(time.Second)

	serverTime.Store(&soon)
	before := mailboxMisses(t, lr.a.service)
	lc.own(0).refused(t, "the read 2 seconds before the predecessor's expiry", []uint64{first})
	requireMisses(t, "the read 2 seconds before the predecessor's expiry", lr.a.service, before, linkMisses{persisting: 1})

	serverTime.Store(&past)
	before = mailboxMisses(t, lr.a.service)
	read := lc.own(0)
	read.delivered(t, "the read past the predecessor's expiry", []uint64{first, last})
	if carried := gapFrames(read.frames); !slices.Equal(carried, []uint64{last}) {
		t.Errorf("the read past the predecessor's expiry told a retention gap on the frames %v, want it on %d, which names the missing copy", carried, last)
	}
	requireMisses(t, "the read past the predecessor's expiry", lr.a.service, before, linkMisses{told: 1})
}
