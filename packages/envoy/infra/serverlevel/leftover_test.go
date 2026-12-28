package serverlevel_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/serverlevel"
)

// named is store A's message number as one that only holders hold, with the holder's next number.
func named(number, next uint64, holders ...string) serverlevel.Named {
	holds := map[string]bool{hub0: false, hub1: false, hub2: false}
	for _, holder := range holders {
		holds[holder] = true
	}
	return serverlevel.Named{Leftover: serverlevel.Leftover{Store: store("A"), Number: number}, Holds: holds, Next: next}
}

func TestALeftoverIsAcceptedOnlyWhereExactlyOneServerHoldsIt(t *testing.T) {
	unasked := named(7, 0, hub0)
	delete(unasked.Holds, hub2)
	for _, row := range []struct {
		name  string
		named serverlevel.Named
		says  string
	}{
		{"one server holds it", named(7, 9, hub0), ""},
		{"two servers hold it", named(7, 9, hub0, hub2), "envoy-nats-0 and envoy-nats-2 hold it"},
		{"three servers hold it", named(7, 9, hub0, hub1, hub2), "envoy-nats-0, envoy-nats-1 and envoy-nats-2 hold it"},
		{"no server holds it", named(7, 0), "no server holds it"},
		{"one server was not asked", unasked, "envoy-nats-2 was not asked"},
		{"the holder's next number is not above it", named(7, 7, hub0), "next number"},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := serverlevel.Accept(hubServers(), []serverlevel.Named{named(3, 7, hub0), row.named})
			if row.says == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, "A")
			require.ErrorContains(t, err, "7")
			require.ErrorContains(t, err, row.says)
			require.NotContains(t, err.Error(), "message 3 ", "only the refused one is named")
		})
	}
}

// Every store ends at 100. The whole copy is 11 to 100.
func TestANamedLeftoverExcusesItselfAndNothingElse(t *testing.T) {
	whole := copyOf{first: 11, last: 100, messages: 90}
	for _, row := range []struct {
		name  string
		hub0  copyOf
		hub1  copyOf
		named []serverlevel.Named
		pairs []string
	}{
		{
			name: "it is not named", hub0: copyOf{first: 3, last: 100, messages: 91}, hub1: whole,
			pairs: []string{"A: envoy-nats-1 < envoy-nats-0", "A: envoy-nats-2 < envoy-nats-0"},
		},
		{
			name: "it is named", hub0: copyOf{first: 3, last: 100, messages: 91}, hub1: whole,
			named: []serverlevel.Named{named(3, 11, hub0)},
		},
		{
			name: "it is named twice", hub0: copyOf{first: 3, last: 100, messages: 92}, hub1: whole,
			named: []serverlevel.Named{named(3, 5, hub0), named(3, 5, hub0)},
			pairs: []string{"A: envoy-nats-1 < envoy-nats-0", "A: envoy-nats-2 < envoy-nats-0"},
		},
		{
			name: "both of two are named", hub0: copyOf{first: 3, last: 100, messages: 92}, hub1: whole,
			named: []serverlevel.Named{named(3, 5, hub0), named(5, 11, hub0)},
		},
		{
			// It holds 3, 5 and all but one of the others' messages, so only its first number shows 5.
			name: "a second one is not named, and its holder lacks a message", hub0: copyOf{first: 3, last: 100, messages: 91}, hub1: whole,
			named: []serverlevel.Named{named(3, 5, hub0)},
			pairs: []string{"A: envoy-nats-1 < envoy-nats-0", "A: envoy-nats-2 < envoy-nats-0"},
		},
		{
			name: "nobody asked for its holder's next number", hub0: copyOf{first: 3, last: 100, messages: 91}, hub1: whole,
			named: []serverlevel.Named{named(3, 0, hub0)},
			pairs: []string{"A: envoy-nats-1 < envoy-nats-0", "A: envoy-nats-2 < envoy-nats-0"},
		},
		{
			// Its count is the others' count, so without the correction all three look level.
			name: "its holder lacks another message", hub0: copyOf{first: 3, last: 100, messages: 90}, hub1: whole,
			named: []serverlevel.Named{named(3, 11, hub0)},
			pairs: []string{"A: envoy-nats-0 < envoy-nats-1", "A: envoy-nats-0 < envoy-nats-2"},
		},
		{
			name: "another server lacks another message", hub0: copyOf{first: 3, last: 100, messages: 91}, hub1: copyOf{first: 11, last: 100, messages: 89},
			named: []serverlevel.Named{named(3, 11, hub0)},
			pairs: []string{"A: envoy-nats-1 < envoy-nats-0", "A: envoy-nats-1 < envoy-nats-2"},
		},
		{
			name: "its holder has dropped it since", hub0: whole, hub1: whole,
			named: []serverlevel.Named{named(3, 11, hub0)},
		},
		{
			name: "two servers each hold one", hub0: copyOf{first: 3, last: 100, messages: 91}, hub1: copyOf{first: 5, last: 100, messages: 91},
			named: []serverlevel.Named{named(3, 11, hub0), named(5, 11, hub1)},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			leftovers, err := serverlevel.Accept(hubServers(), row.named)
			require.NoError(t, err)
			result, _ := compare(t, serverlevel.UnderHold, func(name string, _ time.Duration) server {
				held := map[string]copyOf{hub0: row.hub0, hub1: row.hub1, hub2: whole}[name]
				return holding(map[string]copyOf{"A": held, "B": whole})
			}, func(c *serverlevel.Comparison) { c.Leftovers = leftovers })
			require.Equal(t, row.pairs, pairs(result))
			require.Equal(t, len(row.pairs) == 0, result.Level)
			require.Contains(t, names(result.Passes), "B")
		})
	}
}

// The only message of the store is the leftover, so the two others hold none.
func TestALeftoverCanBeTheWholeStore(t *testing.T) {
	leftovers, err := serverlevel.Accept(hubServers(), []serverlevel.Named{named(3, 0, hub0)})
	require.NoError(t, err)
	result, _ := compare(t, serverlevel.UnderHold, func(name string, _ time.Duration) server {
		c := copyOf{first: 9, last: 8}
		if name == hub0 {
			c = copyOf{first: 3, last: 8, messages: 1}
		}
		return holding(map[string]copyOf{"A": c})
	}, func(c *serverlevel.Comparison) { c.Leftovers = leftovers })
	require.True(t, result.Level, "%+v", result)
}

// envoy-nats-2 started again alone and dropped 21 to 100, which are past their age. envoy-nats-0
// leads and also holds the leftover 15, which never ends: the way down its copy passes over it.
func TestALeftoverIsNoMessageThatTheRestartLost(t *testing.T) {
	leader := []message{{number: 15, age: maxAge + 2*time.Hour, life: -1}}
	leader = append(append(leader, aged(21, 100, maxAge+time.Hour)...), aged(101, 200, time.Hour)...)
	leftovers, err := serverlevel.Accept(hubServers(), []serverlevel.Named{named(15, 21, hub0)})
	require.NoError(t, err)
	result, _ := compare(t, serverlevel.UnderHold, func(name string, _ time.Duration) server {
		s, holds := server{started: time.Hour}, leader
		switch name {
		case hub1:
			holds = leader[1:]
		case hub2:
			s.started, holds = time.Minute, aged(101, 200, time.Hour)
		}
		c := copyWith(holds, 200)
		c.maxAge, c.ownLives = maxAge, true
		s.stores = map[string]copyOf{"A": c}
		return s
	}, func(c *serverlevel.Comparison) {
		c.LastBelow, c.Leftovers = leaderHolding(leader), leftovers
	})
	require.True(t, result.Level, "%+v", result)
}
