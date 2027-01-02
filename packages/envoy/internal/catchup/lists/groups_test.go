package lists

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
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
		g, held := newLogReads(signInGroups, newReadGroups()), heldReads{make(chan struct{}), make(chan uint64, 400)}
		answers := make(chan error, 200)
		for i := range uint64(200) {
			go func() { answers <- g.awaitGroup(t.Context(), c, 1001+i, held.read) }()
		}
		require.Equal(t, uint64(1001), testwait.Receive(t, "the first end of the group", held.began))
		close(held.release)
		for range 200 {
			require.NoError(t, testwait.Receive(t, "the answer to each sign-in of the group", answers))
		}
		require.Equal(t, uint64(2000), <-held.began)
		require.Empty(t, held.began)

		c.Advance(groupFor - time.Second)
		require.NoError(t, g.awaitGroup(t.Context(), c, 2000, held.read))
		require.Empty(t, held.began)
		c.Advance(time.Second)
		require.NoError(t, g.awaitGroup(t.Context(), c, 2000, held.read))
		require.Len(t, held.began, 2)
	})
	t.Run("a fourth group waits for one of three", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := clocktest.New(time.Unix(1798525300, 0))
			g, held := newLogReads(signInGroups, newReadGroups()), heldReads{make(chan struct{}), make(chan uint64, 20)}
			answers := make(chan error, signInGroups+1)
			for i := range uint64(signInGroups) {
				go func() { answers <- g.awaitGroup(t.Context(), c, i*groupSize+1, held.read) }()
				<-held.began
			}
			go func() { answers <- g.awaitGroup(t.Context(), c, signInGroups*groupSize+1, held.read) }()
			synctest.Wait()
			require.Empty(t, held.began)
			close(held.release)
			for range cap(answers) {
				require.NoError(t, <-answers)
			}
			require.Len(t, held.began, signInGroups+2)
		})
	})
	t.Run("the limit of the call alone ends the wait, and the read goes on", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const limit = 9 * time.Second
			c := clocktest.New(time.Unix(1798525300, 0))
			g, held := newLogReads(signInGroups, newReadGroups()), heldReads{make(chan struct{}), make(chan uint64, 20)}
			allTaken(g.turns)
			ctx, stop := c.WithTimeout(t.Context(), limit)
			defer stop()
			answer := make(chan error, 1)
			go func() { answer <- g.awaitGroup(ctx, c, 1, held.read) }()
			synctest.Wait()
			c.Advance(limit - time.Millisecond)
			synctest.Wait()
			require.Empty(t, answer)
			c.Advance(time.Millisecond)
			var again *TryAgain
			require.ErrorAs(t, <-answer, &again)
			require.True(t, again.Crowded)
			require.True(t, again.Group)
			close(held.release)
			g.turns.release()
			require.Equal(t, uint64(1), <-held.began)
			require.Equal(t, uint64(groupSize), <-held.began)
			require.NoError(t, g.awaitGroup(t.Context(), c, 1, held.read))
		})
	})
	t.Run("a group that was not read counts for nobody", func(t *testing.T) {
		c, g := clocktest.New(time.Unix(1798525300, 0)), newLogReads(signInGroups, newReadGroups())
		broken := errors.New("no answer")
		err := g.awaitGroup(t.Context(), c, 1, func(context.Context, uint64) error { return broken })
		var again *TryAgain
		require.ErrorAs(t, err, &again)
		require.ErrorIs(t, err, broken)
		require.False(t, again.Crowded)
		require.False(t, again.Group)
		var crowded *TryAgain
		require.ErrorAs(t, g.awaitGroup(t.Context(), c, 1, func(context.Context, uint64) error { return stores.ErrNoPlace }), &crowded)
		require.True(t, crowded.Crowded)
		require.False(t, crowded.Group, "the reads of the group had no place")
		require.NotErrorIs(t, err, ErrLogTakesNothing)
		err = g.awaitGroup(t.Context(), c, 1, func(context.Context, uint64) error { return context.DeadlineExceeded })
		require.ErrorIs(t, err, ErrLogTakesNothing)
		require.NoError(t, g.awaitGroup(t.Context(), c, 1, func(context.Context, uint64) error { return nil }))
	})
	t.Run("a group counts as read for a minute", func(t *testing.T) {
		c := clocktest.New(time.Unix(1798525300, 0))
		k := NewKeeper(Settings{Clock: c})
		require.True(t, k.GroupIsRead(0))
		require.False(t, k.GroupIsRead(1))
		require.NoError(t, k.signIns.awaitGroup(t.Context(), c, 1, func(context.Context, uint64) error { return nil }))
		require.True(t, k.GroupIsRead(groupSize))
		require.False(t, k.GroupIsRead(groupSize+1))
		c.Advance(groupFor)
		require.False(t, k.GroupIsRead(1))
	})
	t.Run("a session without a number does not wait", func(t *testing.T) {
		c, g := clocktest.New(time.Unix(1798525300, 0)), newLogReads(signInGroups, newReadGroups())
		require.NoError(t, g.awaitGroup(t.Context(), c, 0, nil))
	})
}

func allTaken(turns *groupTurns) (release func()) {
	for range signInGroups {
		turns.take(0)
	}
	return func() {
		for range signInGroups {
			turns.release()
		}
	}
}
