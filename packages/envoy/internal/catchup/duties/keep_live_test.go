//go:build natslive

package duties

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestADutyMovesWhenItsKeyStandsStill(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	first, second := hub.replica(t, "a"), hub.replica(t, "b")
	started, ended := first.keep(t, "renewal")
	work := testwait.Receive(t, "the first replica to hold the duty", started)
	next, _ := second.keep(t, "renewal")
	second.rests(t, 2*time.Second)
	second.looks(t, 2)
	first.writes(t)
	first.conn.Close()

	first.clock.Advance(8*time.Second - time.Millisecond)
	require.NoError(t, work.ctx.Err(), "the work goes on until 8 seconds after the last good write")
	first.clock.Advance(time.Millisecond)
	require.Error(t, work.ctx.Err(), "the work ends 8 seconds after the last good write")
	require.ErrorIs(t, testwait.Receive(t, "the first replica's work to end", ended), errStale)

	second.looks(t, 5)
	require.Empty(t, next, "the duty is taken before its key has stood still for 10 seconds")
	_, duty := hub.duty(t, "renewal")
	require.Equal(t, first.settings.Holder, duty.Holder)
	second.clock.Advance(2 * time.Second)
	testwait.Receive(t, "the second replica to hold the duty", next)
	_, duty = hub.duty(t, "renewal")
	require.Equal(t, second.settings.Holder, duty.Holder)
	require.Equal(t, second.clock.Now().UnixMilli(), duty.Since)
	require.Equal(t, []bool{true}, second.held())
	testwait.Until(t, "the first replica to say that it lost the duty", func() ([]bool, bool) {
		held := first.held()
		return held, len(held) == 2 && !held[1]
	})
}

func TestAHolderThatStoodStillWritesNothing(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	for _, row := range []struct {
		name, duty string
		goesOn     func(t *testing.T, first *replica, work working)
	}{
		{"the lease writes first", "renewal", func(_ *testing.T, first *replica, _ working) { first.clock.Advance(5 * time.Second) }},
		{"the work writes first", "lists", func(t *testing.T, _ *replica, work working) {
			err := work.held.Note(work.ctx, func(duty *stores.Duty) { duty.FirstSeen = json.RawMessage(`{"log_id":"old"}`) })
			require.ErrorIs(t, err, errTaken)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			first, second := hub.replica(t, "a"), hub.replica(t, "b")
			started, ended := first.keep(t, row.duty)
			work := testwait.Receive(t, "the first replica to hold the duty", started)
			next, _ := second.keep(t, row.duty)
			second.rests(t, 2*time.Second)
			second.looks(t, 4)
			second.clock.Advance(2 * time.Second)
			testwait.Receive(t, "the second replica to hold the duty", next)
			taken, _ := hub.duty(t, row.duty)

			row.goesOn(t, first, work)
			require.ErrorIs(t, testwait.Receive(t, "the first replica's work to end", ended), errTaken)
			first.rests(t, 2*time.Second)
			now, _ := hub.duty(t, row.duty)
			require.Equal(t, taken.Value.Seq, now.Value.Seq, "a replica that stood still wrote over the new holder")
		})
	}
}

func TestWhatTheWorkNotesKeepsTheLease(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	relay := testnats.StartUnansweredRelayOn(t, hub.cluster.URLs()[0], recordsPrefix+"duty.lists")
	only := replicaOn(hub.connect(t, relay.URL()), "a")
	started, _ := only.keep(t, "lists")
	work := testwait.Receive(t, "the replica to hold the duty", started)
	for n := range 4 {
		if n == 2 {
			relay.Arm(1)
		}
		noted := fmt.Sprintf(`{"log_id":"log-a","records_id":"records-a","log_last":%d}`, n+1)
		require.NoError(t, work.held.Note(work.ctx, func(duty *stores.Duty) { duty.FirstSeen = json.RawMessage(noted) }))
		require.JSONEq(t, noted, string(work.held.Duty().FirstSeen))
		before, _ := hub.duty(t, "lists")
		only.writes(t)
		after, duty := hub.duty(t, "lists")
		require.Greater(t, after.Value.Seq, before.Value.Seq, "the lease did not write")
		require.JSONEq(t, noted, string(duty.FirstSeen), "the lease wrote over what the work noted")
		require.Equal(t, only.settings.Holder, duty.Holder)
	}
	require.NoError(t, work.ctx.Err())
	require.Equal(t, []bool{true}, only.held())
	require.Empty(t, only.logs.Lines("could not write"))
}

func TestAWorkThatFailsBeginsAgainAfterFiveSeconds(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	only := hub.replica(t, "a")
	starts := make(chan *Held, 4)
	only.start(t, "Keep", func(ctx context.Context) {
		Keep(ctx, only.settings, "looks", func(ctx context.Context, _ func() (*stores.Store, error), held *Held) error {
			starts <- held
			return fmt.Errorf("the store is away")
		})
	})
	held := testwait.Receive(t, "the work to begin", starts)
	only.clock.AwaitArmedCountAt(t, "the lease and the work to wait", only.clock.Now().Add(5*time.Second), 2)
	require.Contains(t, only.logs.String(), "the store is away")
	only.clock.Advance(5*time.Second - time.Millisecond)
	require.Empty(t, starts)
	only.clock.Advance(time.Millisecond)
	require.Same(t, held, testwait.Receive(t, "the work to begin again", starts))
}
