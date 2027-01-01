package lists

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldReads struct {
	release chan struct{}
	began   chan uint64
}

func (h heldReads) read(ctx context.Context, seq uint64) error {
	h.began <- seq
	select {
	case <-h.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestASignInWaitsForItsGroupOnce(t *testing.T) {
	t.Run("200 sign-ins of one group cause two reads", func(t *testing.T) {
		c := clocktest.New(time.Unix(1798525300, 0))
		g, held := newGroups(), heldReads{make(chan struct{}), make(chan uint64, 400)}
		var waiting sync.WaitGroup
		answers := make(chan error, 200)
		for i := range uint64(200) {
			waiting.Go(func() { answers <- g.await(t.Context(), c, 1001+i, held.read) })
		}
		require.Equal(t, uint64(1001), testwait.Receive(t, "the first end of the group", held.began))
		close(held.release)
		waiting.Wait()
		for range 200 {
			require.NoError(t, <-answers)
		}
		require.Equal(t, uint64(2000), <-held.began)
		require.Empty(t, held.began)

		c.Advance(groupFor - time.Second)
		require.NoError(t, g.await(t.Context(), c, 2000, held.read))
		require.Empty(t, held.began)
		c.Advance(time.Second)
		require.NoError(t, g.await(t.Context(), c, 2000, held.read))
		require.Len(t, held.began, 2)
	})
	t.Run("a fifth group waits for one of four", func(t *testing.T) {
		c := clocktest.New(time.Unix(1798525300, 0))
		g, held := newGroups(), heldReads{make(chan struct{}), make(chan uint64, 20)}
		answers := make(chan error, 5)
		for i := range uint64(groupReads) {
			go func() { answers <- g.await(t.Context(), c, i*groupSize+1, held.read) }()
			testwait.Receive(t, "a group's first read", held.began)
		}
		go func() { answers <- g.await(t.Context(), c, 4*groupSize+1, held.read) }()
		c.AwaitArmed(t, "the fifth wait", 2*groupReads+1)
		require.Empty(t, held.began)
		close(held.release)
		for range 5 {
			require.NoError(t, testwait.Receive(t, "a group", answers))
		}
		require.Len(t, held.began, 6)
	})
	t.Run("7 seconds end the wait, and the read goes on", func(t *testing.T) {
		c := clocktest.New(time.Unix(1798525300, 0))
		g, held := newGroups(), heldReads{make(chan struct{}), make(chan uint64, 20)}
		for range groupReads {
			g.reads <- struct{}{}
		}
		answer := make(chan error, 1)
		go func() { answer <- g.await(t.Context(), c, 1, held.read) }()
		c.AwaitArmed(t, "the wait", 1)
		c.Advance(SignInWait - time.Millisecond)
		require.Empty(t, answer)
		c.Advance(time.Millisecond)
		var again *TryAgain
		require.ErrorAs(t, testwait.Receive(t, "the end of the wait", answer), &again)
		require.True(t, again.Crowded)
		require.True(t, again.Group)
		close(held.release)
		<-g.reads
		require.Equal(t, uint64(1), testwait.Receive(t, "the read that nobody waits for", held.began))
		require.Equal(t, uint64(groupSize), testwait.Receive(t, "its second end", held.began))
		require.NoError(t, g.await(t.Context(), c, 1, held.read))
	})
	t.Run("a group that was not read counts for nobody", func(t *testing.T) {
		c, g := clocktest.New(time.Unix(1798525300, 0)), newGroups()
		broken := errors.New("no answer")
		err := g.await(t.Context(), c, 1, func(context.Context, uint64) error { return broken })
		var again *TryAgain
		require.ErrorAs(t, err, &again)
		require.ErrorIs(t, err, broken)
		require.False(t, again.Crowded)
		require.False(t, again.Group)
		var crowded *TryAgain
		require.ErrorAs(t, g.await(t.Context(), c, 1, func(context.Context, uint64) error { return stores.ErrNoPlace }), &crowded)
		require.True(t, crowded.Crowded)
		require.False(t, crowded.Group, "the reads of the group had no place")
		require.NotErrorIs(t, err, ErrLogTakesNothing)
		err = g.await(t.Context(), c, 1, func(context.Context, uint64) error { return context.DeadlineExceeded })
		require.ErrorIs(t, err, ErrLogTakesNothing)
		require.NoError(t, g.await(t.Context(), c, 1, func(context.Context, uint64) error { return nil }))
	})
	t.Run("a group counts as read for a minute", func(t *testing.T) {
		c := clocktest.New(time.Unix(1798525300, 0))
		k := NewKeeper(Settings{Clock: c})
		require.True(t, k.GroupIsRead(0))
		require.False(t, k.GroupIsRead(1))
		require.NoError(t, k.groups.await(t.Context(), c, 1, func(context.Context, uint64) error { return nil }))
		require.True(t, k.GroupIsRead(groupSize))
		require.False(t, k.GroupIsRead(groupSize+1))
		c.Advance(groupFor)
		require.False(t, k.GroupIsRead(1))
	})
	t.Run("a session without a number does not wait", func(t *testing.T) {
		c, g := clocktest.New(time.Unix(1798525300, 0)), newGroups()
		require.NoError(t, g.await(t.Context(), c, 0, nil))
	})
}
