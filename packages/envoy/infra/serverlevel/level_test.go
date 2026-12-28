package serverlevel_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/serverlevel"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	hub0 = "envoy-nats-0"
	hub1 = "envoy-nats-1"
	hub2 = "envoy-nats-2"
)

func hubServers() []string { return []string{hub0, hub1, hub2} }

func store(name string) serverlevel.Store { return serverlevel.Store{Account: "$G", Name: name} }

// copyOf is what a server's /jsz says of its own copy of a store.
type copyOf struct {
	first, last, messages uint64
	maxAge                time.Duration
	ownLives              bool
}

// server is what one server answers at one moment.
type server struct {
	// down is why its monitoring port does not open, and sick is what its /healthz answers with 503.
	down, sick string
	// off: the server runs without JetStream.
	off bool
	// id is its server id, its name where empty, and jszID the id its /jsz answers, id where empty.
	id, jszID string
	// started is when it started, before the comparison began.
	started time.Duration
	stores  map[string]copyOf
	// unlisted is how many more stores its /jsz counts than it lists.
	unlisted int
}

// script is what each server answers, at a time since the comparison began.
type script func(name string, at time.Duration) server

// port is one server's monitoring port, which answers as nats-server's does.
type port struct {
	server
	began time.Time
}

func (p port) Get(_ context.Context, path string, into any) error {
	id := p.id
	answer := map[string]any{}
	switch path {
	case "/varz":
		answer = map[string]any{"server_id": id, "server_name": "n", "start": p.began.Add(-p.started)}
	case "/healthz":
		if p.sick != "" {
			return fmt.Errorf("/healthz answered 503: %s", p.sick)
		}
		answer = map[string]any{"status": "ok"}
	case "/jsz?accounts=true&streams=true&config=true&limit=-1":
		if p.jszID != "" {
			id = p.jszID
		}
		answer = map[string]any{"server_id": id}
		if p.off {
			answer["disabled"] = true
			break
		}
		streams := []any{}
		for name, c := range p.stores {
			streams = append(streams, map[string]any{
				"name":   name,
				"config": map[string]any{"name": name, "max_age": c.maxAge, "allow_msg_ttl": c.ownLives},
				"state":  map[string]any{"messages": c.messages, "bytes": 1, "first_seq": c.first, "last_seq": c.last},
			})
		}
		answer["streams"] = len(streams) + p.unlisted
		answer["account_details"] = []any{map[string]any{"name": "a tag", "id": "$G", "stream_detail": streams}}
	default:
		return errors.New("no such path: " + path)
	}
	body, err := json.Marshal(answer)
	if err != nil {
		return err
	}
	return json.Unmarshal(body, into)
}

// compare runs one comparison over the script on a bubble's clock, and answers what it found and
// how long it took.
func compare(t *testing.T, limit time.Duration, says script, change ...func(*serverlevel.Comparison)) (result serverlevel.Result, took time.Duration) {
	t.Helper()
	testwait.Bubble(t, func(t testing.TB) {
		began := time.Now()
		comparison := serverlevel.Comparison{
			Servers: hubServers(),
			Open: func(_ context.Context, name string) (serverlevel.Monitor, func(), error) {
				answers := says(name, time.Since(began))
				if answers.down != "" {
					return nil, nil, errors.New(answers.down)
				}
				if answers.id == "" {
					answers.id = "id of " + name
				}
				return port{server: answers, began: began}, func() {}, nil
			},
			Clock: clock.Real(),
			Limit: limit,
		}
		for _, f := range change {
			f(&comparison)
		}
		var err error
		result, err = comparison.Run(context.Background())
		require.NoError(t, err)
		took = time.Since(began)
	})
	return result, took
}

// holding is a server that started an hour before the comparison and holds stores.
func holding(stores map[string]copyOf) server { return server{started: time.Hour, stores: stores} }

// names are the stores of a result's passes.
func names(passes []serverlevel.Pass) []string {
	var out []string
	for _, pass := range passes {
		out = append(out, pass.Store.Name)
	}
	return out
}

// pairs are the servers that a result names behind, as "store: server < other".
func pairs(result serverlevel.Result) []string {
	var out []string
	for _, left := range result.Left {
		for _, behind := range left.Behind {
			out = append(out, left.Store.Name+": "+behind.Server+" < "+behind.Than)
		}
	}
	return out
}

func TestThreeServersThatHoldTheSameAreLevelAfterOneMinute(t *testing.T) {
	result, took := compare(t, serverlevel.UnderHold, func(name string, _ time.Duration) server {
		s := holding(map[string]copyOf{"A": {first: 5, last: 90, messages: 40}, "B": {first: 1, last: 9, messages: 9}})
		if name == hub1 {
			s.started = 2 * time.Hour
		}
		return s
	})
	require.True(t, result.Level)
	require.Equal(t, time.Minute, took)
	require.Equal(t, []string{"A", "B"}, names(result.Passes))
	require.Empty(t, result.Left)
	require.Empty(t, result.Unread)

	starts := result.Passes[0].Starts
	require.Len(t, starts, 3)
	require.Equal(t, time.Hour, starts[hub0].Sub(starts[hub1]), "each server's own start time is kept")

	kept, err := json.Marshal(result.Passes)
	require.NoError(t, err)
	var read []serverlevel.Pass
	require.NoError(t, json.Unmarshal(kept, &read))
	require.Equal(t, names(result.Passes), names(read))
	for server, start := range starts {
		require.True(t, start.Equal(read[0].Starts[server]), "%s's start survives the journal", server)
	}
	require.True(t, result.Passes[0].At.Equal(read[0].At))
}

func TestAServerWithFewerMessagesIsBehindBothOthers(t *testing.T) {
	result, took := compare(t, serverlevel.UnderHold, func(name string, _ time.Duration) server {
		c := copyOf{first: 1, last: 100, messages: 100}
		if name == hub1 {
			c.messages = 99
		}
		return holding(map[string]copyOf{"A": c, "B": {first: 1, last: 3, messages: 3}})
	})
	require.False(t, result.Level)
	require.Equal(t, serverlevel.UnderHold, took)
	require.Equal(t, []string{"B"}, names(result.Passes))
	require.Equal(t, []string{"A: envoy-nats-1 < envoy-nats-0", "A: envoy-nats-1 < envoy-nats-2"}, pairs(result))
	behind := result.Left[0].Behind[0]
	require.True(t, behind.Fewer)
	require.False(t, behind.Later)
	require.Equal(t, serverlevel.Copy{First: 1, Last: 100, Messages: 99}, behind.Reading)
	require.Equal(t, serverlevel.Copy{First: 1, Last: 100, Messages: 100}, behind.ThanReading)
}

func TestAServerWithoutTheOldestMessagesIsBehindAtAnEqualCount(t *testing.T) {
	result, _ := compare(t, serverlevel.UnderHold, func(name string, _ time.Duration) server {
		c := copyOf{first: 1, last: 100, messages: 50}
		if name == hub2 {
			c.first = 2
		}
		return holding(map[string]copyOf{"A": c})
	})
	require.False(t, result.Level)
	require.Equal(t, []string{"A: envoy-nats-2 < envoy-nats-0", "A: envoy-nats-2 < envoy-nats-1"}, pairs(result))
	require.True(t, result.Left[0].Behind[0].Later)
	require.False(t, result.Left[0].Behind[0].Fewer)
}

// Clients write one message a second, and one server lacks five old ones: over a minute its highest
// count passes the others' lowest. Under the hold nothing writes, and the same loss shows.
func TestALossSmallerThanAMinutesWritesPassesBeforeTheHoldAndIsFoundUnderIt(t *testing.T) {
	lacks := func(name string, last uint64) server {
		c := copyOf{first: 1, last: last, messages: last}
		if name == hub1 {
			c.messages -= 5
		}
		return holding(map[string]copyOf{"A": c})
	}
	before, _ := compare(t, serverlevel.BeforeHold, func(name string, at time.Duration) server {
		return lacks(name, 1000+uint64(at/time.Second))
	})
	require.True(t, before.Level)

	under, took := compare(t, serverlevel.UnderHold, func(name string, _ time.Duration) server { return lacks(name, 2000) })
	require.False(t, under.Level)
	require.Empty(t, under.Passes, "a pass from before the hold does not count under it")
	require.Equal(t, []string{"A: envoy-nats-1 < envoy-nats-0", "A: envoy-nats-1 < envoy-nats-2"}, pairs(under))
	require.Equal(t, serverlevel.UnderHold, took)
}

// A is level until two minutes, B only from three, so no one minute shows both.
func TestEachStorePassesOnItsOwn(t *testing.T) {
	result, took := compare(t, serverlevel.UnderHold, func(name string, at time.Duration) server {
		a, b := copyOf{first: 1, last: 10, messages: 10}, copyOf{first: 1, last: 10, messages: 10}
		if name == hub0 && at > 2*time.Minute {
			a.messages = 9
		}
		if name == hub0 && at < 3*time.Minute {
			b.messages = 9
		}
		return holding(map[string]copyOf{"A": a, "B": b})
	})
	require.True(t, result.Level)
	require.Equal(t, []string{"A", "B"}, names(result.Passes))
	require.Equal(t, 3*time.Minute, took, "B passes at the first reading that shows it level")
}

func TestAStartAfterAPassTakesThePassBack(t *testing.T) {
	restarted := 2 * time.Minute
	says := func(lost uint64) script {
		return func(name string, at time.Duration) server {
			a, b := copyOf{first: 1, last: 10, messages: 10}, copyOf{first: 1, last: 10, messages: 10}
			if name == hub0 && at < 4*time.Minute {
				b.messages = 9
			}
			s := server{started: time.Hour}
			if name == hub2 && at >= restarted {
				s.started = -restarted
				a.messages -= lost
			}
			s.stores = map[string]copyOf{"A": a, "B": b}
			return s
		}
	}
	lost, _ := compare(t, serverlevel.UnderHold, says(1))
	require.False(t, lost.Level)
	require.Equal(t, []string{"B"}, names(lost.Passes))
	require.Equal(t, []string{"A: envoy-nats-2 < envoy-nats-0", "A: envoy-nats-2 < envoy-nats-1"}, pairs(lost))

	whole, _ := compare(t, serverlevel.UnderHold, says(0))
	require.True(t, whole.Level)
	starts := whole.Passes[0].Starts
	require.Equal(t, time.Hour+restarted, starts[hub2].Sub(starts[hub0]), "A passed again after the start")
}

// Before its start the server held everything, and since then it does not: a minute that holds
// readings from both sides of the start would show it level.
func TestAMinuteDoesNotReachAcrossAStart(t *testing.T) {
	result, _ := compare(t, 90*time.Second, func(name string, at time.Duration) server {
		s := holding(map[string]copyOf{"A": {first: 1, last: 10, messages: 10}})
		if name == hub2 && at >= 30*time.Second {
			s.started = -30 * time.Second
			s.stores = map[string]copyOf{"A": {first: 1, last: 10, messages: 9}}
		}
		return s
	})
	require.False(t, result.Level)
	require.Empty(t, result.Passes)
	require.Equal(t, []string{"A: envoy-nats-2 < envoy-nats-0", "A: envoy-nats-2 < envoy-nats-1"}, pairs(result))
}

// The server was behind before its start. The limit ends before a whole minute has shown what it
// holds since, so nothing is said of it.
func TestWhatAServerLackedBeforeItsStartIsNotReportedAfterIt(t *testing.T) {
	result, _ := compare(t, 2*time.Minute+50*time.Second, func(name string, at time.Duration) server {
		s := holding(map[string]copyOf{"A": {first: 1, last: 10, messages: 10}})
		if name != hub2 {
			return s
		}
		switch {
		case at < 2*time.Minute:
			s.stores = map[string]copyOf{"A": {first: 1, last: 10, messages: 9}}
		case at < 2*time.Minute+20*time.Second:
			return server{down: "no such pod"}
		default:
			s.started = -2 * time.Minute
		}
		return s
	})
	require.False(t, result.Level)
	require.Empty(t, result.Unread)
	require.Equal(t, []serverlevel.Left{{Store: store("A")}}, result.Left)
}

func TestNoStorePassesWhileOneServerLacksAStore(t *testing.T) {
	both := map[string]copyOf{"A": {first: 1, last: 10, messages: 10}, "B": {first: 1, last: 4, messages: 4}}
	result, _ := compare(t, serverlevel.UnderHold, func(name string, _ time.Duration) server {
		if name == hub1 {
			return holding(map[string]copyOf{"A": both["A"]})
		}
		return holding(both)
	})
	require.False(t, result.Level)
	require.Empty(t, result.Passes)
	require.Len(t, result.Left, 2)
	require.Equal(t, []string{"B: envoy-nats-1 < envoy-nats-0"}, pairs(result))
	require.True(t, result.Left[1].Behind[0].Absent)
	require.Equal(t, serverlevel.Copy{First: 1, Last: 4, Messages: 4}, result.Left[1].Behind[0].ThanReading)

	later, took := compare(t, serverlevel.UnderHold, func(name string, at time.Duration) server {
		if name == hub1 && at < 2*time.Minute {
			return holding(map[string]copyOf{"A": both["A"]})
		}
		return holding(both)
	})
	require.True(t, later.Level)
	require.Equal(t, 3*time.Minute, took, "B needs a whole minute on all three servers")
}

func TestAServerThatCannotBeReadIsNeverLevel(t *testing.T) {
	whole := map[string]copyOf{"A": {first: 1, last: 10, messages: 10}}
	for _, row := range []struct {
		name string
		bad  server
		says string
	}{
		{"its port does not open", server{down: "no such pod"}, "no such pod"},
		{"its healthz does not answer 200", server{sick: "stream write error", stores: whole}, "stream write error"},
		{"it runs without JetStream", server{off: true}, "JetStream"},
		{"it does not list every store that it counts", server{unlisted: 1, stores: whole}, "counts 2 stores and lists 1"},
		{"it starts again during the reading", server{jszID: "another", stores: whole}, "another"},
		{"its port reaches another server", server{id: "id of " + hub0, stores: whole}, hub0},
	} {
		t.Run(row.name, func(t *testing.T) {
			result, _ := compare(t, serverlevel.UnderHold, func(name string, _ time.Duration) server {
				if name == hub1 {
					return row.bad
				}
				return holding(whole)
			})
			require.False(t, result.Level)
			require.Empty(t, result.Passes)
			require.Len(t, result.Unread, 1)
			require.Equal(t, hub1, result.Unread[0].Server)
			require.Contains(t, result.Unread[0].Reason, row.says)
			require.Equal(t, []serverlevel.Left{{Store: store("A")}}, result.Left)
		})
	}
}

// One reading fails at two minutes. A had passed, and keeps its pass once the server answers again
// with the same start. B is whole from then on, and needs a minute with no hole in it.
func TestAReadingThatFailsBeginsTheMinuteAgainAndKeepsThePasses(t *testing.T) {
	result, took := compare(t, serverlevel.UnderHold, func(name string, at time.Duration) server {
		if name == hub2 && at == 2*time.Minute {
			return server{down: "refused"}
		}
		b := copyOf{first: 1, last: 10, messages: 10}
		if name == hub2 && at < 2*time.Minute {
			b.messages = 9
		}
		a := copyOf{first: 1, last: 10, messages: 10}
		if name == hub2 && at > 2*time.Minute {
			a.messages = 9
		}
		return holding(map[string]copyOf{"A": a, "B": b})
	})
	require.True(t, result.Level)
	require.Equal(t, 3*time.Minute+10*time.Second, took)
}

func TestTheComparisonEndsAtItsLimit(t *testing.T) {
	level := map[string]copyOf{"A": {first: 1, last: 10, messages: 10}}
	t.Run("before the first whole minute no store has passed", func(t *testing.T) {
		result, took := compare(t, 50*time.Second, func(string, time.Duration) server { return holding(level) })
		require.False(t, result.Level)
		require.Equal(t, []serverlevel.Left{{Store: store("A")}}, result.Left)
		require.Equal(t, 50*time.Second, took)
	})
	t.Run("a server that does not answer does not hold it past the limit", func(t *testing.T) {
		result, took := compare(t, serverlevel.UnderHold, func(string, time.Duration) server { return holding(level) },
			func(c *serverlevel.Comparison) {
				c.Open = func(ctx context.Context, _ string) (serverlevel.Monitor, func(), error) {
					<-ctx.Done()
					return nil, nil, ctx.Err()
				}
			})
		require.False(t, result.Level)
		require.Len(t, result.Unread, 3)
		require.Equal(t, serverlevel.UnderHold, took)
	})
}

func TestTheComparisonRefusesFewerThanThreeServers(t *testing.T) {
	_, err := serverlevel.Comparison{Servers: []string{hub0, hub1}, Clock: clock.Real(), Limit: serverlevel.UnderHold}.Run(t.Context())
	require.ErrorContains(t, err, "3 servers")
}

func TestTheCallersEndIsAnError(t *testing.T) {
	testwait.Bubble(t, func(t testing.TB) {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		result, err := serverlevel.Comparison{
			Servers: hubServers(), Clock: clock.Real(), Limit: serverlevel.BeforeHold,
			Open: func(context.Context, string) (serverlevel.Monitor, func(), error) {
				return nil, nil, errors.New("refused")
			},
		}.Run(ctx)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.False(t, result.Level)
	})
}
