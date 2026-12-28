//go:build unix

package natscallout

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natslevel"
)

func hubConn(t *testing.T, service *Service) *nats.Conn {
	t.Helper()
	testwait.Receive(t, "the service's first try of its hub to end", service.hub.dialled)
	return service.hub.conn
}

func hubOver(t *testing.T, conn *nats.Conn, pending int, deliver func(*nats.Msg)) *natsHub {
	t.Helper()
	hub := newNATSHub(func() (*nats.Conn, error) { return conn, nil }, pending, deliver)
	t.Cleanup(hub.stop)
	testwait.Receive(t, "the hub to take its connection", hub.dialled)
	return hub
}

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
	hub := hubOver(t, conn, 1, func(*nats.Msg) {})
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
			hub := hubOver(t, conn, requests+1, func(msg *nats.Msg) {
				if string(msg.Data) == "request 0" {
					close(entered)
					<-release
				}
				answered <- string(msg.Data)
			})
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

type gatedDialer struct{ gate *sync.RWMutex }

type gatedConn struct {
	net.Conn
	gate *sync.RWMutex
}

func (d gatedDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := net.Dial(network, address)
	return gatedConn{conn, d.gate}, err
}

func (c gatedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.gate.RLock()
	defer c.gate.RUnlock()
	return n, err
}

// TestLoginLevelLoopAnswersWhatIsOnItsWayToALeftQueue leaves a queue while the requests that the server
// sent to it still stand unread on the connection.
func TestLoginLevelLoopAnswersWhatIsOnItsWayToALeftQueue(t *testing.T) {
	t.Parallel()
	const requests = 5
	_, url := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	gate := &sync.RWMutex{}
	conn, err := nats.Connect(url, nats.SetCustomDialer(gatedDialer{gate}))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	answered := make(chan string, requests)
	hub := hubOver(t, conn, requests, func(msg *nats.Msg) { answered <- string(msg.Data) })
	sub, err := hub.Subscribe(natslevel.Queue(1))
	require.NoError(t, err)
	require.NoError(t, hub.RoundTrip(t.Context()))
	sender := testnats.Connect(t, url)

	gate.Lock()
	for index := range requests {
		require.NoError(t, sender.Publish(authSubject, fmt.Appendf(nil, "request %d", index)))
	}
	require.NoError(t, sender.FlushWithContext(testnats.Context(t)))
	sub.Leave()
	gate.Unlock()
	for index := range requests {
		require.Equal(t, fmt.Sprintf("request %d", index), testwait.Receive(t, "a request on its way to the queue that the service left", answered))
	}
	testwait.Receive(t, "the queue's reader to end", sub.(*natsSub).ended)
}

func TestLoginLevelLoopAnswersARequestThatWaitsWhileItReadsTheRefusal(t *testing.T) {
	t.Parallel()
	const requests = 4
	_, url := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	conn := testnats.Connect(t, url)
	entered, release := make(chan struct{}), make(chan struct{})
	answered := make(chan string, requests)
	hub := hubOver(t, conn, requests, func(msg *nats.Msg) {
		if string(msg.Data) == "request 0" {
			close(entered)
			<-release
		}
		answered <- string(msg.Data)
	})
	sub, err := hub.Subscribe(natslevel.Queue(1))
	require.NoError(t, err)
	require.NoError(t, hub.RoundTrip(t.Context()))
	sender := testnats.Connect(t, url)
	want := make([]string, requests)
	for index := range want {
		want[index] = fmt.Sprintf("request %d", index)
		require.NoError(t, sender.Publish(authSubject, []byte(want[index])))
	}
	testwait.Receive(t, "the first request's answer to begin", entered)
	require.NoError(t, sender.FlushWithContext(testnats.Context(t)))
	require.NoError(t, hub.RoundTrip(t.Context()))

	require.NoError(t, sub.Refused())
	close(release)
	got := make([]string, requests)
	for index := range got {
		got[index] = testwait.Receive(t, "a request that waited", answered)
	}
	require.ElementsMatch(t, want, got)
}

func TestLoginLevelLoopKeepsTheDropsOfALeftQueue(t *testing.T) {
	t.Parallel()
	const held, waiting, dropped = 1, 1, 3
	_, url := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	conn := testnats.Connect(t, url)
	entered, release := make(chan struct{}, held+waiting), make(chan struct{})
	hub := hubOver(t, conn, waiting, func(*nats.Msg) { entered <- struct{}{}; <-release })
	sub, err := hub.Subscribe(natslevel.Queue(1))
	require.NoError(t, err)
	require.NoError(t, hub.RoundTrip(t.Context()))
	sender := testnats.Connect(t, url)
	require.NoError(t, sender.Publish(authSubject, nil))
	testwait.Receive(t, "the first request's answer to begin", entered)
	for range waiting + dropped {
		require.NoError(t, sender.Publish(authSubject, nil))
	}
	require.NoError(t, sender.FlushWithContext(testnats.Context(t)))
	require.NoError(t, hub.RoundTrip(t.Context()))
	sub.Leave()
	close(release)
	testwait.Receive(t, "the queue's reader to end", sub.(*natsSub).ended)
	require.Empty(t, hub.left())
	require.Equal(t, dropped, hub.countDropped())
}

// TestLoginLevelLoopTakesALateConnectForSilence delays the key past the sign-in timeout of a real
// server, which then never judges it.
func TestLoginLevelLoopTakesALateConnectForSilence(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, "authorization { timeout: 0.2, users: [{ user: service, password: service }] }\n", nil, false)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	tried := make(chan struct{}, 100)
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = client.Close() }()
				server, err := net.Dial("tcp", strings.TrimPrefix(url, "nats://"))
				if err != nil {
					return
				}
				defer func() { _ = server.Close() }()
				go func() {
					time.Sleep(500 * time.Millisecond)
					_, _ = io.Copy(server, client)
				}()
				_, _ = io.Copy(client, server)
				tried <- struct{}{}
			}()
		}
	}()
	conn, err := nats.Connect("nats://"+listener.Addr().String(), nats.UserInfo("service", "service"), nats.RetryOnFailedConnect(true),
		nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond), nats.IgnoreAuthErrorAbort())
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	hub := hubOver(t, conn, 1, func(*nats.Msg) {})
	for range 5 {
		testwait.Receive(t, "a try to end", tried)
		_, connected, keyRefused := hub.Connection()
		require.False(t, connected)
		require.False(t, keyRefused, "the hub's silence reads as a refusal of the key: %v", conn.LastError())
	}
	require.ErrorContains(t, conn.LastError(), "Authentication Timeout")
}

func TestLoginLevelLoopStartsBesideASilentHub(t *testing.T) {
	t.Parallel()
	settings := serviceSettings(t, "", testnats.NewCalloutKeys(t))
	settings.URLs = nil
	var tried atomic.Int32
	for range 3 {
		silent, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		settings.URLs = append(settings.URLs, "nats://"+silent.Addr().String())
		var held []net.Conn
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			for {
				conn, err := silent.Accept()
				if err != nil {
					return
				}
				tried.Add(1)
				held = append(held, conn)
			}
		}()
		t.Cleanup(func() {
			_ = silent.Close()
			<-ended
			for _, conn := range held {
				_ = conn.Close()
			}
		})
	}
	fake := clocktest.New(time.Unix(1_000_000, 0))
	service, err := start(t.Context(), settings, Deps{Clock: fake}, Decide)
	require.NoError(t, err)
	require.ErrorIs(t, service.LoginReady(), ErrLoginPending)
	fake.Advance(loginPendingBound)
	require.NoError(t, service.LoginReady())
	require.Equal(t, LoginState{Level: noLevel}, service.LoginState())
	service.Close()
	require.Less(t, int(tried.Load()), len(settings.URLs), "the start or the end of the service waited until each address had been tried")
}

func TestLoginLevelLoopReportsAConnectionThatCannotBeSetUp(t *testing.T) {
	t.Parallel()
	fault := errors.New("no such option")
	service := &Service{clock: clock.Real(), answer: &answerer{}, login: newLoginStatus(time.Now()),
		hub: newNATSHub(func() (*nats.Conn, error) { return nil, fault }, 1, func(*nats.Msg) {})}
	t.Cleanup(service.hub.stop)
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		(&loginLoop{hub: service.hub, offered: []int{0}, report: service.takeLoginAnswer}).run(ctx)
	}()
	require.ErrorIs(t, service.Ready(testwait.Context(t)), fault)
	stop()
	testwait.Receive(t, "the loop to end", ended)
}
