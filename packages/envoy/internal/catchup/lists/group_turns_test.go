package lists

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func TestTheGroupsThatWaitAreReadInTheOrderOfTheLog(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := clocktest.New(time.Unix(1798525300, 0))
		g := newLogReads(1, newReadGroups())
		began, ends := make(chan uint64, 1), make(chan struct{})
		asksFor := func(groups ...uint64) {
			for _, group := range groups {
				go func() {
					_ = g.awaitGroup(t.Context(), c, group*groupSize+1, func(_ context.Context, seq uint64) error {
						if seq%groupSize == 1 {
							began <- groupOf(seq)
							<-ends
						}
						return nil
					})
				}()
				synctest.Wait()
			}
		}
		next := func() uint64 {
			ends <- struct{}{}
			return <-began
		}
		asksFor(30)
		require.Equal(t, uint64(30), <-began)
		asksFor(50, 10, 40)
		require.Equal(t, uint64(40), next())
		asksFor(39, 60, 41)
		for _, group := range []uint64{41, 50, 60, 10, 39} {
			require.Equal(t, group, next())
		}
		ends <- struct{}{}
	})
}
