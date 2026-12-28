//go:build unix

package natscallout

import (
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natslevel"
)

func TestLoginLevelLoopNamesTheLevelsUnderItsSettings(t *testing.T) {
	t.Parallel()
	rule := loginRule{name: "hold", setting: "BROKER_HOLD", on: func(s Settings) bool { return s.Account == "held" }}
	levels := []answerableLevel{{level: 0}, {level: 1}, {level: 2, rules: []loginRule{rule}}}
	require.Equal(t, "envoy-broker-callout levels=0-1", loginName(offered(levels, Settings{})))
	require.Equal(t, "envoy-broker-callout levels=0-2", loginName(offered(levels, Settings{Account: "held"})))
}

// TestLoginLevelLoopReadsTheHubsRefusals holds the adapter to a real server that accepts one queue.
func TestLoginLevelLoopReadsTheHubsRefusals(t *testing.T) {
	t.Parallel()
	accepting := func(level int) string {
		return fmt.Sprintf("jetstream {}\nauthorization { users: [{ user: service, password: service, permissions: { publish: [answers], subscribe: [%q] } }] }\n",
			authSubject+" "+natslevel.Queue(level))
	}
	server, url := testnats.StartConfig(t, accepting(1), []string{"-js"}, false)
	conn, err := nats.Connect(url, nats.UserInfo("service", "service"), nats.PermissionErrOnSubscribe(true), nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond),
		nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	hub := newNATSHub(conn, 1, func(*nats.Msg) {})
	t.Cleanup(hub.stop)
	subs := map[int]levelSub{}
	for level := range 3 {
		subs[level], err = hub.Subscribe(natslevel.Queue(level))
		require.NoError(t, err)
	}
	accepted := func() (levels []int) {
		t.Helper()
		require.NoError(t, conn.Publish("example.refused", nil))
		require.NoError(t, hub.RoundTrip(t.Context()))
		for level := range 3 {
			if err := subs[level].Refused(); err == nil {
				levels = append(levels, level)
			} else {
				require.ErrorContains(t, err, natslevel.Queue(level))
			}
		}
		return levels
	}
	require.Equal(t, []int{1}, accepted())

	require.NoError(t, server.Reload(t, accepting(2)))
	require.NoError(t, conn.ForceReconnect())
	testwait.Until(t, "the service to connect again", func() (uint64, bool) {
		testwait.Receive(t, "a change of the connection", hub.Changed())
		epoch, connected, _ := hub.Connection()
		return epoch, connected && epoch > 0
	})
	require.Equal(t, []int{2}, accepted(), "after a reconnect to a hub that accepts another level")
}

// TestLoginLevelLoopFollowsAQueueTakenFromARunningServer edits a hub's file by hand, which no render of
// the hub component does: a running server then takes the queue away that the service holds.
func TestLoginLevelLoopFollowsAQueueTakenFromARunningServer(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	accepting := func(level int) string {
		return fmt.Sprintf("jetstream {}\nauthorization { users: [{ nkey: %s, permissions: { subscribe: [%q] } }] }\n", keys.ServicePublic, authSubject+" "+natslevel.Queue(level))
	}
	server, url := testnats.StartConfig(t, accepting(1), []string{"-js"}, false)
	service := startServiceWith(t, serviceSettings(t, url, keys), Deps{Metrics: NewMetrics(metrics.New())}, Decide)
	requireLoginLevel(t, service, 1)
	require.NoError(t, server.Reload(t, accepting(0)))
	testwait.Until(t, "the service to follow the server to level 0", func() (LoginState, bool) {
		state := service.LoginState()
		return state, state == LoginState{Level: 0}
	})
}

// TestLoginLevelLoopAnswersWhatALeftQueueHolds leaves a queue while the requests that it was given still
// wait behind one that is being answered.
func TestLoginLevelLoopAnswersWhatALeftQueueHolds(t *testing.T) {
	t.Parallel()
	const requests = 5
	for _, row := range []struct {
		name  string
		leave func(*nats.Conn, *natsSub)
	}{
		{"a queue that the hub accepts", func(_ *nats.Conn, s *natsSub) { s.Leave() }},
		{"a queue that a lost connection held", func(c *nats.Conn, s *natsSub) { c.Close(); s.Leave() }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
			conn := testnats.Connect(t, url)
			entered, release := make(chan struct{}), make(chan struct{})
			answered := make(chan string, requests+1)
			hub := newNATSHub(conn, requests+1, func(msg *nats.Msg) {
				if string(msg.Data) == "request 0" {
					close(entered)
					<-release
				}
				answered <- string(msg.Data)
			})
			t.Cleanup(hub.stop)
			sub, err := hub.Subscribe(natslevel.Queue(1))
			require.NoError(t, err)
			require.NoError(t, hub.RoundTrip(t.Context()))
			sender := testnats.Connect(t, url)
			for index := range requests {
				require.NoError(t, sender.Publish(authSubject, fmt.Appendf(nil, "request %d", index)))
			}
			testwait.Receive(t, "the first request's answer to begin", entered)
			require.NoError(t, sender.FlushWithContext(testnats.Context(t)))
			require.NoError(t, hub.RoundTrip(t.Context()))

			row.leave(conn, sub.(*natsSub))
			close(release)
			for index := range requests {
				require.Equal(t, fmt.Sprintf("request %d", index), testwait.Receive(t, "a request of the queue that the service left", answered))
			}
			testwait.Receive(t, "the queue's reader to end", sub.(*natsSub).ended)
			require.Zero(t, hub.countDropped())
		})
	}
}
