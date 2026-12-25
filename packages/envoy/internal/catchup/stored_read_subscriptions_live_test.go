//go:build natslive

package catchup_test

import (
	"errors"
	"fmt"
	"maps"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func awaitStoredReadCounts(t *testing.T, r *rig, member int, what string, want map[string]int) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		counts := map[string]int{}
		for _, sub := range storedReadsOf(t, r.cluster, member) {
			counts[sub.Subject]++
		}
		return fmt.Sprintf("member %s lists %v, want %v", r.cluster.Name(member), counts, want), maps.Equal(counts, want)
	})
}

// A stored-read subscription that the client refuses is added again at the slots' next turn,
// though the count of slots covered stays as it was (R3: one queue subscription to each stored-read
// subject for each slot the replica holds): a replica that takes all 72 slots has its 72nd
// subscription to the session's stored-read subject refused once, and holds 71 to it and 72 to each
// other; one renewal period later on its slot clock it holds 72 to each.
func TestARefusedStoredReadSubscriptionIsAddedAgainAtTheNextTurn(t *testing.T) {
	subjects := catchuptest.StoredReadSubjects()
	refusedSubject := subjects[0]
	var refused atomic.Bool
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{slots: catchup.SlotHooks{Subscribing: func(subject string, held int) error {
		if subject == refusedSubject && held == catchup.RateSlotCount-1 && refused.CompareAndSwap(false, true) {
			return errors.New("the test refuses this subscription")
		}
		return nil
	}}})
	const bound = 3 * time.Minute
	for !refused.Load() {
		if a.slotRun.Now() >= bound {
			t.Fatalf("after %s on its slot clock the replica never added a 72nd subscription to %s", bound, refusedSubject)
		}
		a.slotRun.Step(t, time.Second)
	}
	short, full := map[string]int{}, map[string]int{}
	for _, subject := range subjects {
		short[subject], full[subject] = catchup.RateSlotCount, catchup.RateSlotCount
	}
	short[refusedSubject] = catchup.RateSlotCount - 1
	awaitStoredReadCounts(t, r, 0, "the replica's subscriptions with one refused", short)
	a.slotRun.Step(t, catchup.SlotRenewal)
	awaitStoredReadCounts(t, r, 0, "the refused subscription added again at the next turn", full)
}
