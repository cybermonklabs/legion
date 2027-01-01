package bus_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

const (
	stateRequest   = "STREAM.INFO"
	messageRequest = "STREAM.MSG.GET"

	leadersState   = `{"config":{"num_replicas":3},"state":{"last_seq":9},"cluster":{"leader":"n1","leader_since":"2026-01-01T00:00:00Z"}}`
	leadersMessage = `{"message":{"subject":"s.a","seq":7,"data":"eA=="}}`
	noSuchMessage  = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
	noSuchStream   = `{"error":{"code":404,"err_code":10059,"description":"stream not found"}}`
)

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestARawRequestIsAskedAgainWhileAnotherServerThanTheLeaderAnswers(t *testing.T) {
	cut := errors.New("the connection was cut")
	unavailable := eventlinetest.APIError{Family: messageRequest, Caller: "LeaderAsks.Request", Code: 10008}
	for _, row := range []struct {
		name, family string
		first        string
		failure      error
		leaders      string
		asked        int
		lines        []eventlinetest.APIError
	}{
		{name: "the leader's state", family: stateRequest, first: leadersState, asked: 1},
		{name: "the leader's message", family: messageRequest, first: leadersMessage, asked: 1},
		{name: "the leader holds no such message", family: messageRequest, first: noSuchMessage, asked: 1},
		{name: "a request that failed", family: messageRequest, failure: cut, asked: 1},
		{name: "a state that names no leader", family: stateRequest, first: `{"config":{"num_replicas":3},"state":{"last_seq":7},"cluster":{"replicas":[{"name":"n2"}]}}`, leaders: leadersState, asked: 2},
		{name: "a state that names another peer as the leader", family: stateRequest, first: `{"config":{"num_replicas":3},"state":{"last_seq":7},"cluster":{"leader":"n2","leader_since":"2026-01-01T00:00:00Z","replicas":[{"name":"n2"}]}}`, leaders: leadersState, asked: 2},
		{name: "a state from a server without a term", family: stateRequest, first: `{"config":{"num_replicas":3},"state":{"last_seq":7},"cluster":{"leader":"n2"}}`, leaders: leadersState, asked: 2},
		{name: "a server without a leader is asked for a message", family: messageRequest, first: testnats.Unavailable, leaders: leadersMessage, asked: 2, lines: []eventlinetest.APIError{unavailable}},
		{name: "a server that does not know the stream", family: messageRequest, first: noSuchStream, leaders: noSuchMessage, asked: 2, lines: []eventlinetest.APIError{{Family: messageRequest, Caller: "LeaderAsks.Request", Code: 10059}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			lines := eventlinetest.Install(t, eventline.Listener, "replica-a", time.Hour)
			synctest.Test(t, func(t *testing.T) {
				asked := 0
				reply, err := new(bus.LeaderAsks).Request(t.Context(), row.family, func(context.Context) (*nats.Msg, error) {
					if asked++; asked > 1 {
						return &nats.Msg{Data: []byte(row.leaders)}, nil
					}
					return &nats.Msg{Data: []byte(row.first)}, row.failure
				})
				require.ErrorIs(t, err, row.failure)
				require.Equal(t, row.asked, asked)
				switch {
				case row.failure != nil:
				case row.asked == 1:
					require.Equal(t, row.first, string(reply.Data))
				default:
					require.Equal(t, row.leaders, string(reply.Data))
				}
			})
			require.Equal(t, row.lines, lines.APIErrors(t))
		})
	}
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestTheFirstAnswerCanSayThatAStreamIsMissing(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "replica-a", time.Hour)
	synctest.Test(t, func(t *testing.T) {
		var asks bus.LeaderAsks
		began, asked := time.Now(), 0
		for range 2 {
			_, err := asks.Request(t.Context(), stateRequest, func(context.Context) (*nats.Msg, error) {
				asked++
				return &nats.Msg{Data: []byte(noSuchStream)}, nil
			})
			require.True(t, bus.BucketMissing(err), "%v", err)
			require.NotErrorIs(t, err, bus.ErrNoLeaderAnswered)
		}
		require.Equal(t, 2, asked)
		require.Zero(t, time.Since(began))
	})
	missing := eventlinetest.APIError{Family: stateRequest, Caller: "LeaderAsks.Request", Code: 10059}
	require.Equal(t, []eventlinetest.APIError{missing, missing}, lines.APIErrors(t))
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestARequestThatNoLeaderAnswersEndsAfterASecond(t *testing.T) {
	for _, row := range []struct {
		name, family, answer string
		code                 int
		missing              bool
	}{
		{name: "a state", family: stateRequest, answer: `{"config":{"num_replicas":3},"state":{"last_seq":7},"cluster":{}}`},
		{name: "a message", family: messageRequest, answer: testnats.Unavailable, code: 10008},
		{name: "a message of a stream that no server knows", family: messageRequest, answer: noSuchStream, code: 10059, missing: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			lines := eventlinetest.Install(t, eventline.Listener, "replica-a", time.Hour)
			total := 0
			synctest.Test(t, func(t *testing.T) {
				var asks bus.LeaderAsks
				answer := row.answer
				request := func() (asked int, took time.Duration, err error) {
					began := time.Now()
					_, err = asks.Request(t.Context(), row.family, func(context.Context) (*nats.Msg, error) {
						asked++
						return &nats.Msg{Data: []byte(answer)}, nil
					})
					return asked, time.Since(began), err
				}
				for _, whole := range []bool{true, false, false} {
					asked, took, err := request()
					total += asked
					require.Equal(t, row.missing, bus.BucketMissing(err), "%v", err)
					require.Equal(t, !row.missing, errors.Is(err, bus.ErrNoLeaderAnswered), "%v", err)
					if whole {
						require.Equal(t, time.Second, took)
						require.Greater(t, asked, 10)
					} else {
						require.Zero(t, took)
						require.Equal(t, 1, asked)
					}
				}
				asks.LeaderAnswered()
				asked, took, err := request()
				total += asked
				require.Error(t, err)
				require.Equal(t, time.Second, took, "the leader has answered since, and the next request asks for no second of its own")
			})
			var want []eventlinetest.APIError
			if row.code != 0 {
				for range total {
					want = append(want, eventlinetest.APIError{Family: row.family, Caller: "LeaderAsks.Request", Code: row.code})
				}
			}
			require.Equal(t, want, lines.APIErrors(t))
		})
	}
}
