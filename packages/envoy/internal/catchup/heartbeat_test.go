package catchup_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup"
)

func TestTheWaitOfARefusalIsDrawnAtRandomBetweenOneAndFiveSeconds(t *testing.T) {
	t.Parallel()
	drawn := map[uint64]int{}
	for range 1000 {
		wait := catchup.Unavailable("a-request").Refusal.RetryAfterMs
		require.GreaterOrEqual(t, wait, uint64(1000))
		require.LessOrEqual(t, wait, uint64(5000))
		drawn[wait/1000]++
	}
	for second := uint64(1); second <= 4; second++ {
		require.Greater(t, drawn[second], 100, "waits of %d seconds of 1000: %v", second, drawn)
	}
}

func TestTheMomentOfARenewalIsDrawnAtRandomBetweenSixAndEightMinutesBeforeTheEnd(t *testing.T) {
	t.Parallel()
	drawn := map[int]int{}
	for range 1000 {
		before := catchup.RenewBefore()
		require.GreaterOrEqual(t, before, 6*time.Minute)
		require.LessOrEqual(t, before, 8*time.Minute)
		drawn[int((before-6*time.Minute)/(30*time.Second))]++
	}
	for half := range 4 {
		require.Greater(t, drawn[half], 100, "renewals of 1000 by half minute: %v", drawn)
	}
}
