package serverlevel_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/serverlevel"
)

const maxAge = 72 * time.Hour

// message is one stored message: how old it is when the comparison begins, and its own life.
type message struct {
	number uint64
	age    time.Duration
	life   time.Duration
}

// aged are the messages from first to last, each of one age.
func aged(first, last uint64, age time.Duration) []message {
	var out []message
	for n := first; n <= last; n++ {
		out = append(out, message{number: n, age: age})
	}
	return out
}

// without are messages but the ones numbered lost.
func without(messages []message, lost ...uint64) []message {
	var out []message
	for _, m := range messages {
		gone := false
		for _, n := range lost {
			gone = gone || m.number == n
		}
		if !gone {
			out = append(out, m)
		}
	}
	return out
}

// copyWith is the copy that holds messages, in a store whose last number is last.
func copyWith(messages []message, last uint64) copyOf {
	return copyOf{first: messages[0].number, last: last, messages: uint64(len(messages))}
}

// leaderHolding answers as the leader of a store that holds messages does.
func leaderHolding(messages []message) serverlevel.LastBelow {
	began := time.Now()
	return func(_ context.Context, s serverlevel.Store, below uint64) (serverlevel.Message, error) {
		if s != store("A") {
			return serverlevel.Message{}, errors.New("no such store")
		}
		for i := len(messages) - 1; i >= 0; i-- {
			if m := messages[i]; m.number < below {
				return serverlevel.Message{Number: m.number, Stored: began.Add(-m.age), Life: m.life}, nil
			}
		}
		return serverlevel.Message{}, nil
	}
}

// The store's last number is 200. envoy-nats-0 started again a minute before the comparison and the
// others an hour before, unless a row says else.
func TestAServerThatStartedAgainAloneIsNotBehindForMessagesPastTheirEnd(t *testing.T) {
	past, young := aged(1, 100, maxAge+time.Hour), aged(101, 200, time.Hour)
	all := append(append([]message{}, past...), young...)
	// kept is a store with gaps, as a bucket has them: every second number is gone.
	var kept []message
	for _, m := range all {
		if m.number%2 == 0 {
			kept = append(kept, m)
		}
	}
	lived := func(number uint64, age, life time.Duration) message {
		return message{number: number, age: age, life: life}
	}
	unanswered := func(context.Context, serverlevel.Store, uint64) (serverlevel.Message, error) {
		return serverlevel.Message{}, errors.New("permissions violation")
	}
	for _, row := range []struct {
		name string
		// others is what the two others hold, and alone what the server that started again holds.
		others, alone []message
		// other is what envoy-nats-1 holds where it is not others.
		other []message
		// leader is what the leader holds where it is not others, and asks takes its place.
		leader   []message
		asks     serverlevel.LastBelow
		cannot   bool
		maxAge   time.Duration
		ownLives bool
		together bool
		level    bool
		age      string
	}{
		{name: "it dropped only messages past max_age", others: all, alone: young, maxAge: maxAge, level: true},
		{name: "it also dropped one that is not past it", others: all, alone: without(young, 101), maxAge: maxAge, age: "message 101"},
		{name: "it also lacks a message above its first", others: all, alone: without(young, 150), maxAge: maxAge, age: "lacks others"},
		{name: "the store has no max_age", others: all, alone: young},
		{name: "nobody can ask the leader", others: all, alone: young, maxAge: maxAge, cannot: true, age: "nobody can ask"},
		{name: "the leader's answer is refused", others: all, alone: young, maxAge: maxAge, asks: unanswered, age: "permissions violation"},
		{name: "it leads the store itself", others: all, alone: young, maxAge: maxAge, leader: young, age: "holds none"},
		{name: "the others started with it", others: all, alone: young, maxAge: maxAge, together: true},
		{name: "another server lacks messages too", others: all, other: without(all, 1, 2), alone: young, maxAge: maxAge},
		{name: "a store with gaps", others: kept, alone: without(kept, evens(2, 100)...), maxAge: maxAge, level: true},
		{name: "a store with gaps, and one more is gone", others: kept, alone: without(kept, append(evens(2, 100), 150)...), maxAge: maxAge, age: "lacks others"},
		{
			name:   "it dropped messages past their own life",
			others: append([]message{lived(90, 2*time.Hour, time.Hour), lived(95, 2*time.Hour, time.Hour)}, young...), alone: young,
			ownLives: true, level: true,
		},
		{
			name:   "it lacks an older message whose own life has not ended",
			others: append([]message{lived(90, 2*time.Hour, 9*time.Hour), lived(95, 2*time.Hour, time.Hour)}, young...), alone: young,
			ownLives: true, age: "message 90",
		},
		{
			name:   "it lacks an old message that never ends",
			others: append([]message{lived(90, maxAge+time.Hour, -1), lived(95, maxAge+time.Hour, 0)}, young...), alone: young,
			maxAge: maxAge, ownLives: true, age: "message 90",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			result, _ := compare(t, serverlevel.UnderHold, func(name string, _ time.Duration) server {
				s, holds := server{started: time.Hour}, row.others
				if name == hub1 && row.other != nil {
					holds = row.other
				}
				if name == hub0 {
					holds = row.alone
					if !row.together {
						s.started = time.Minute
					}
				}
				c := copyWith(holds, 200)
				c.maxAge, c.ownLives = row.maxAge, row.ownLives
				s.stores = map[string]copyOf{"A": c}
				return s
			}, func(c *serverlevel.Comparison) {
				switch {
				case row.cannot:
				case row.asks != nil:
					c.LastBelow = row.asks
				case row.leader != nil:
					c.LastBelow = leaderHolding(row.leader)
				default:
					c.LastBelow = leaderHolding(row.others)
				}
			})
			require.Equal(t, row.level, result.Level, "%+v", result)
			if row.level {
				return
			}
			want := []string{"A: envoy-nats-0 < envoy-nats-1", "A: envoy-nats-0 < envoy-nats-2"}
			if row.other != nil {
				want = append(want, "A: envoy-nats-1 < envoy-nats-2")
			}
			require.Equal(t, want, pairs(result))
			if age := result.Left[0].Behind[0].Age; row.age == "" {
				require.Empty(t, age)
			} else {
				require.Contains(t, age, row.age)
			}
		})
	}
}

// evens are the even numbers from first to last.
func evens(first, last uint64) []uint64 {
	var out []uint64
	for n := first; n <= last; n += 2 {
		out = append(out, n)
	}
	return out
}

// The question goes to the leader only for a server that started again alone, in a store whose
// messages end: a hub that is level sends none.
func TestALevelHubAsksTheLeaderNothing(t *testing.T) {
	asked := 0
	result, _ := compare(t, serverlevel.UnderHold, func(name string, _ time.Duration) server {
		s := holding(map[string]copyOf{"A": {first: 1, last: 10, messages: 10, maxAge: maxAge}})
		if name == hub2 {
			s.started = time.Minute
		}
		return s
	}, func(c *serverlevel.Comparison) {
		c.LastBelow = func(context.Context, serverlevel.Store, uint64) (serverlevel.Message, error) {
			asked++
			return serverlevel.Message{}, nil
		}
	})
	require.True(t, result.Level)
	require.Zero(t, asked)
}

// A leader that does not answer does not hold the comparison past its limit.
func TestALeaderThatDoesNotAnswerEndsAtTheLimit(t *testing.T) {
	result, took := compare(t, serverlevel.UnderHold, func(name string, _ time.Duration) server {
		s := holding(map[string]copyOf{"A": {first: 1, last: 10, messages: 10, maxAge: maxAge}})
		if name == hub2 {
			s = server{started: time.Minute, stores: map[string]copyOf{"A": {first: 5, last: 10, messages: 6, maxAge: maxAge}}}
		}
		return s
	}, func(c *serverlevel.Comparison) {
		c.LastBelow = func(ctx context.Context, _ serverlevel.Store, _ uint64) (serverlevel.Message, error) {
			<-ctx.Done()
			return serverlevel.Message{}, ctx.Err()
		}
	})
	require.False(t, result.Level)
	require.Equal(t, []string{"A: envoy-nats-2 < envoy-nats-0", "A: envoy-nats-2 < envoy-nats-1"}, pairs(result))
	require.Equal(t, serverlevel.UnderHold, took)
}
