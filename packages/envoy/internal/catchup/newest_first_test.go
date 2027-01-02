package catchup_test

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup"
)

func TestASignInThatGivesUpAsItsPlaceComesLeavesItToTheNext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		places := catchup.NewSignInPlaces(1)
		require.True(t, places.Take(t.Context()))
		waits := func(ctx context.Context) <-chan bool {
			has := make(chan bool, 1)
			go func() { has <- places.Take(ctx) }()
			synctest.Wait()
			return has
		}
		next := waits(t.Context())
		ctx, giveUp := context.WithCancel(t.Context())
		newest := waits(ctx)
		places.ReleaseAfter(giveUp)
		require.False(t, <-newest)
		require.True(t, <-next)
		ended, end := context.WithCancel(t.Context())
		end()
		require.False(t, places.Take(ended), "the one place counts twice")
	})
}
