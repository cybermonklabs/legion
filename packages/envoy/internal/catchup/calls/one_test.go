package calls

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
)

func TestATextHasEndedOnlyAfterTwoAnswers(t *testing.T) {
	t.Parallel()
	unread := errors.New("no answer")
	for _, row := range []struct {
		name    string
		answers []error
		stands  bool
		again   bool
	}{
		{name: "the leader has it at once", answers: []error{nil}, stands: true},
		{name: "the leader has it a second later", answers: []error{bus.ErrNoMessage, nil}, stands: true},
		{name: "the value has a broken header", answers: []error{bus.ErrBrokenHeader}, stands: true},
		{name: "the leader lacks it twice", answers: []error{bus.ErrNoMessage, bus.ErrNoMessage}},
		{name: "no answer", answers: []error{unread}, again: true},
		{name: "no answer after a miss", answers: []error{bus.ErrNoMessage, unread}, again: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var asked []time.Time
			moving := clocktest.New(readStored)
			moving.MoveAtEachArm(t)
			o := &oneCall{Calls: New(Settings{Clock: moving})}
			value, stands, err := o.twice(t.Context(), "the text is unread", func() (bus.StreamValue, error) {
				asked = append(asked, moving.Now())
				return bus.StreamValue{Seq: 7}, row.answers[len(asked)-1]
			})
			require.Len(t, asked, len(row.answers))
			if len(asked) == 2 {
				require.Equal(t, time.Second, asked[1].Sub(asked[0]))
			}
			require.Equal(t, row.stands, stands)
			if row.again {
				var again *lists.TryAgain
				require.ErrorAs(t, err, &again)
				require.Equal(t, "the text is unread", again.Why)
				return
			}
			require.NoError(t, err)
			require.Equal(t, row.stands, value.Seq == 7)
		})
	}
}

func TestWhereTheCopyOfACIEventStands(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                 string
		found                chains.Found
		over                 bool
		stands, ended, again bool
	}{
		{name: "a copy of the session", found: chains.Here, stands: true},
		{name: "a copy of the session that ends within the hour", found: chains.Here, over: true, stands: true},
		{name: "a copy of another session", found: chains.Foreign},
		{name: "a copy that none of the servers has", found: chains.Nowhere, ended: true},
		{name: "a copy that none of the servers can read", found: chains.Unread, ended: true},
		{name: "a copy below the first one that has ended", found: chains.Below, over: true, ended: true},
		{name: "a copy below the first one", found: chains.Below, again: true},
		{name: "a copy that the leader lacks", found: chains.Absent, again: true},
		{name: "an aged copy that no server has answered for", found: chains.NoAnswer, over: true, again: true},
		{name: "an old copy while a server is silent", found: chains.NoAnswer, again: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stands, ended, err := copyLook{chains.Single{Found: row.found}, row.over}.stands()
			require.Equal(t, row.stands, stands)
			require.Equal(t, row.ended, ended)
			if !row.again {
				require.NoError(t, err)
				return
			}
			var again *lists.TryAgain
			require.ErrorAs(t, err, &again)
			require.Equal(t, "the copy that names the event is unread", again.Why)
		})
	}
}

func TestTheTextsOfCIEventsAreReadOneAtATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		calls := New(Settings{Clock: clock.Real()})
		began := time.Now()
		var done sync.WaitGroup
		for range 20 {
			done.Go(func() {
				o := &oneCall{Calls: calls}
				_, stands, err := o.twice(t.Context(), "the text is unread", func() (bus.StreamValue, error) {
					time.Sleep(10 * time.Millisecond)
					return bus.StreamValue{}, nil
				})
				assert.NoError(t, err)
				assert.True(t, stands)
				assert.Equal(t, []time.Duration{10 * time.Millisecond}, o.texts, "the wait for the turn is no part of the read")
			})
		}
		done.Wait()
		require.Equal(t, 200*time.Millisecond, time.Since(began))
	})
}

func TestNoTextWaitsForACallThatSleeps(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		calls := New(Settings{Clock: clock.Real()})
		go func() {
			sleeper := &oneCall{Calls: calls}
			_, _, _ = sleeper.twice(t.Context(), "the text is unread", func() (bus.StreamValue, error) { return bus.StreamValue{}, bus.ErrNoMessage })
		}()
		synctest.Wait()
		began := time.Now()
		o := &oneCall{Calls: calls}
		_, stands, err := o.twice(t.Context(), "the text is unread", func() (bus.StreamValue, error) { return bus.StreamValue{}, nil })
		require.NoError(t, err)
		require.True(t, stands)
		require.Zero(t, time.Since(began))
	})
}

func TestACallThatEndsBeforeItsTurnReadsNothing(t *testing.T) {
	t.Parallel()
	calls := New(Settings{Clock: clock.Real()})
	calls.oneTurn <- struct{}{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	o := &oneCall{Calls: calls}
	_, _, err := o.twice(ctx, "the text is unread", func() (bus.StreamValue, error) {
		t.Error("a text was read out of turn")
		return bus.StreamValue{}, nil
	})
	var again *lists.TryAgain
	require.ErrorAs(t, err, &again)
	require.Equal(t, "the text is unread", again.Why)
	require.Empty(t, o.texts)
}
