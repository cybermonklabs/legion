package stores_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/stores"
)

func TestHangingMailCannotTakeReadinessOrWritePlaces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		places := stores.NewPlaces()
		var release []stores.Place
		for _, kind := range []stores.Kind{stores.HeartbeatMail, stores.SignIn, stores.Change, stores.Mail, stores.Receipt, stores.Refuse, stores.TopicRead, stores.Duties, stores.Tool, stores.Backlog} {
			for range stores.ReadShares()[kind] {
				held, err := places.Take(t.Context(), kind)
				require.NoError(t, err)
				release = append(release, held)
			}
		}
		defer func() {
			for _, done := range release {
				done.Release()
			}
		}()
		done, err := places.Take(t.Context(), stores.Readiness)
		require.NoError(t, err)
		done.Release()
		write, err := places.TakeWrite(t.Context(), stores.Mail)
		require.NoError(t, err)
		write.Release()
		began := time.Now()
		_, err = places.Take(t.Context(), stores.HeartbeatMail)
		require.ErrorIs(t, err, stores.ErrNoPlace)
		require.Equal(t, time.Second, time.Since(began))
	})
}

func TestAReadOfMailWaitsForAPlaceAlmostToTheEndOfItsCall(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		places := stores.NewPlaces()
		for range stores.ReadShares()[stores.Mail] {
			held, err := places.Take(t.Context(), stores.Mail)
			require.NoError(t, err)
			defer held.Release()
		}
		ctx, cancel := context.WithTimeout(t.Context(), 9*time.Second)
		defer cancel()
		began := time.Now()
		_, err := places.Take(ctx, stores.Mail)
		require.ErrorIs(t, err, stores.ErrNoPlace)
		require.NoError(t, ctx.Err())
		require.Greater(t, time.Since(began), 8*time.Second)
	})
}

func TestTheWritesOfSignInsKeepNoOtherWriteOut(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		places := stores.NewPlaces()
		for range 512 {
			held, err := places.TakeWrite(t.Context(), stores.SignIn)
			require.NoError(t, err)
			defer held.Release()
		}
		_, err := places.TakeWrite(t.Context(), stores.SignIn)
		require.ErrorIs(t, err, stores.ErrNoPlace)
		began := time.Now()
		other, err := places.TakeWrite(t.Context(), stores.Change)
		require.NoError(t, err)
		defer other.Release()
		require.Zero(t, time.Since(began))
	})
}

func TestAllReadSharesTogetherAdmitAtMostOneThousand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		places := stores.NewPlaces()
		var release []stores.Place
		for kind, limit := range stores.ReadShares() {
			for range limit {
				done, err := places.Take(t.Context(), stores.Kind(kind))
				require.NoError(t, err)
				release = append(release, done)
			}
		}
		require.Len(t, release, 1000)
		for kind := range stores.ReadShares() {
			_, err := places.Take(t.Context(), stores.Kind(kind))
			require.ErrorIs(t, err, stores.ErrNoPlace)
		}
		for _, done := range release {
			done.Release()
		}
	})
}

func TestACancelledRequestTakesNoPlace(t *testing.T) {
	places := stores.NewPlaces()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := places.Take(ctx, stores.Readiness)
	require.ErrorIs(t, err, context.Canceled)
	var held []stores.Place
	for range stores.ReadShares()[stores.Readiness] {
		place, err := places.Take(t.Context(), stores.Readiness)
		require.NoError(t, err)
		held = append(held, place)
	}
	for _, place := range held {
		place.Release()
	}
	_, err = places.Take(t.Context(), stores.Kind(255))
	require.Error(t, err)
}

func TestATimedOutCallerKeepsItsPlaceUntilTheUnderlyingReadEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		places := stores.NewPlaces()
		var held []stores.Place
		for range stores.ReadShares()[stores.Readiness] - 1 {
			place, err := places.Take(t.Context(), stores.Readiness)
			require.NoError(t, err)
			held = append(held, place)
		}
		release := make(chan struct{})
		began := make(chan struct{})
		ended := make(chan error, 1)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		go func() {
			_, err := stores.Request(ctx, nil, places, stores.Readiness, func() (int, error) {
				close(began)
				<-release
				return 1, nil
			})
			ended <- err
		}()
		<-began
		require.ErrorIs(t, <-ended, context.DeadlineExceeded)
		_, err := places.Take(t.Context(), stores.Readiness)
		require.ErrorIs(t, err, stores.ErrNoPlace)
		close(release)
		synctest.Wait()
		place, err := places.Take(t.Context(), stores.Readiness)
		require.NoError(t, err)
		place.Release()
		for _, place := range held {
			place.Release()
		}
	})
}
