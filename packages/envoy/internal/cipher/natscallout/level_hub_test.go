//go:build unix

package natscallout

import (
	"bufio"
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

func following(hub *natsHub) nats.Option {
	return func(o *nats.Options) error {
		down := func(_ *nats.Conn, err error) { hub.hear(false, err) }
		up := func(*nats.Conn) { hub.hear(true, nil) }
		o.DisconnectedErrCB, o.ReconnectErrCB, o.ConnectedCB, o.ReconnectedCB = down, down, up, up
		return nil
	}
}

func hubOver(t *testing.T, pending int, deliver func(*nats.Msg), url string, options ...nats.Option) (*natsHub, *nats.Conn) {
	t.Helper()
	hub := newNATSHub(pending, clock.Real())
	conn, err := nats.Connect(url, append([]nats.Option{following(hub)}, options...)...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	hub.start(func() (*nats.Conn, error) { return conn, nil }, deliver)
	testwait.Receive(t, "the hub to take its connection", hub.dialled)
	return hub, conn
}

func awaitConnected(t *testing.T, hub *natsHub) uint64 {
	t.Helper()
	return testwait.Until(t, "the hub to see its connection", func() (uint64, bool) {
		epoch, connected, _ := hub.Connection()
		return epoch, connected
	})
}

func reconnect(t *testing.T, conn *nats.Conn) {
	t.Helper()
	again, hears := make(chan struct{}, 1), conn.ReconnectHandler()
	conn.SetReconnectHandler(func(conn *nats.Conn) {
		hears(conn)
		signal(again)
	})
	require.NoError(t, conn.ForceReconnect())
	testwait.Receive(t, "the service to hear that it is connected again", again)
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
	hub, conn := hubOver(t, 1, func(*nats.Msg) {}, url, nats.UserInfo("service", "service"), nats.PermissionErrOnSubscribe(true), nats.MaxReconnects(-1),
		nats.ReconnectWait(10*time.Millisecond), nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
	subs := map[int]levelSub{}
	for level := range 3 {
		sub, err := hub.Subscribe(natslevel.Queue(level))
		require.NoError(t, err)
		subs[level] = sub
	}
	accepted := func() (levels []int) {
		t.Helper()
		require.NoError(t, conn.Publish("example.refused", nil))
		require.NoError(t, hub.RoundTrip(t.Context(), func() bool { return false }))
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
	reconnect(t, conn)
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
			entered, release := make(chan struct{}), make(chan struct{})
			answered := make(chan string, requests+1)
			hub, conn := hubOver(t, requests+1, func(msg *nats.Msg) {
				if string(msg.Data) == "request 0" {
					close(entered)
					<-release
				}
				answered <- string(msg.Data)
			}, url)
			sub, err := hub.Subscribe(natslevel.Queue(1))
			require.NoError(t, err)
			require.NoError(t, hub.RoundTrip(t.Context(), func() bool { return false }))
			sender := testnats.Connect(t, url)
			for index := range requests {
				require.NoError(t, sender.Publish(authSubject, fmt.Appendf(nil, "request %d", index)))
			}
			testwait.Receive(t, "the first request's answer to begin", entered)
			require.NoError(t, sender.FlushWithContext(testnats.Context(t)))
			require.NoError(t, hub.RoundTrip(t.Context(), func() bool { return false }))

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

func TestLoginLevelLoopDropsPastThePendingByteLimitThenDrainsOnClose(t *testing.T) {
	t.Parallel()
	const queued, payloadBytes = 64, 1 << 20
	const countLimit = queued + 2
	_, url := testnats.StartConfig(t, "jetstream {}\nmax_payload: 1048576\n", []string{"-js"}, true)
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	answered := make(chan int, countLimit+1)
	hub, conn := hubOver(t, countLimit, func(msg *nats.Msg) {
		if msg.Data[0] == 0 {
			close(entered)
			<-release
		}
		answered <- int(msg.Data[0])
	}, url)
	level, err := hub.Subscribe(natslevel.Queue(1))
	require.NoError(t, err)
	sub := level.(*natsSub)
	require.NoError(t, hub.RoundTrip(t.Context(), func() bool { return false }))
	sender := testnats.Connect(t, url)
	defer sender.Close()

	require.NoError(t, sender.Publish(authSubject, []byte{0}))
	testwait.Receive(t, "the first delivery to block", entered)
	payload := make([]byte, payloadBytes)
	for index := 1; index < queued; index++ {
		payload[0] = byte(index)
		require.NoError(t, sender.Publish(authSubject, payload))
	}
	const encodedHeaderBytes = len("NATS/1.0\r\nTest: bytes\r\n\r\n")
	payload[0] = queued
	last := nats.NewMsg(authSubject)
	last.Header.Set("Test", "bytes")
	last.Data = payload[:len(payload)-encodedHeaderBytes]
	require.NoError(t, sender.PublishMsg(last))
	require.NoError(t, sender.Publish(authSubject, []byte{queued + 1}))

	type pending struct{ messages, bytes, dropped int }
	got := testwait.Until(t, "NATS to admit or drop the message over the byte limit", func() (pending, bool) {
		dropped, err := sub.sub.Dropped()
		require.NoError(t, err)
		messages, bytes, err := sub.sub.Pending()
		require.NoError(t, err)
		return pending{messages, bytes, dropped}, dropped > 0 || messages > queued
	})
	require.Equal(t, 1, got.dropped, "the count limit has room for the overflow message")
	require.Equal(t, queued, got.messages)
	require.Equal(t, 64<<20, got.bytes)

	conn.Close()
	unblock()
	testwait.Receive(t, "the queue's reader to end", sub.ended)
	require.Len(t, answered, queued+1)
	for index := range queued + 1 {
		require.Equal(t, index, <-answered)
	}
	require.Equal(t, 1, hub.countDropped())
}

// TestLoginLevelLoopLeavesAQueueWhileItsConnectionIsLost holds the subscription out of what nats.go
// sends again on its next connection. The hub reads as connected only once nats.go's callback has
// run, so a loss counts only after that.
func TestLoginLevelLoopLeavesAQueueWhileItsConnectionIsLost(t *testing.T) {
	t.Parallel()
	server, url := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	hub, conn := hubOver(t, 1, func(*nats.Msg) {}, url, nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond))
	sub, err := hub.Subscribe(natslevel.Queue(1))
	require.NoError(t, err)
	require.NoError(t, hub.RoundTrip(t.Context(), func() bool { return false }))
	awaitConnected(t, hub)

	server.Stop(t)
	testwait.Until(t, "the hub to see its connection lost", func() (bool, bool) {
		_, connected, _ := hub.Connection()
		return connected, !connected
	})
	sub.Leave()
	require.Zero(t, conn.NumSubscriptions())
}

// TestLoginLevelLoopReadsAConnectionThatItsCallbacksAndNATSBothCallUp tells the hub of each change by hand,
// since nats.go's callbacks run later than the connection that they tell of.
func TestLoginLevelLoopReadsAConnectionThatItsCallbacksAndNATSBothCallUp(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	conn := testnats.Connect(t, url)
	fake := clocktest.New(time.Unix(1_000_000, 0))
	hub := newNATSHub(1, fake)
	hub.take(conn, nil)
	hears := func(up bool, err error) (connected bool, keyRefused time.Time) {
		t.Helper()
		select {
		case <-hub.Changed():
		default:
		}
		hub.hear(up, err)
		testwait.Receive(t, "the hub to tell the loop of a change", hub.Changed())
		_, connected, keyRefused = hub.Connection()
		return connected, keyRefused
	}
	connected, refused := hears(true, nil)
	require.True(t, connected)
	require.Zero(t, refused)
	connected, refused = hears(false, nats.ErrStaleConnection)
	require.False(t, connected)
	require.Zero(t, refused, "a connection that ended is no refusal")

	arrived := fake.Now()
	for _, next := range []error{nats.ErrAuthorization, nats.ErrStaleConnection, nats.ErrAuthorization} {
		connected, refused = hears(false, next)
		require.False(t, connected)
		require.Equal(t, arrived, refused, "a refusal counts from its arrival, whatever another address says after it: %v", next)
		fake.Advance(time.Second)
	}
	connected, refused = hears(true, nil)
	require.True(t, connected)
	require.Zero(t, refused, "a connection that stands ends the refusal")
	_, refused = hears(false, nats.ErrStaleConnection)
	require.Zero(t, refused, "the loss of a connection that stood after a refusal is no refusal")

	conn.Close()
	connected, _ = hears(true, nil)
	require.False(t, connected, "a connection that has ended since the callback was called")
}

// TestLoginLevelLoopWaitsForItsConnection holds the time between nats.go's word that the connection is up
// and the dial's return of it.
func TestLoginLevelLoopWaitsForItsConnection(t *testing.T) {
	t.Parallel()
	hub := newNATSHub(1, clock.Real())
	hub.hear(true, nil)
	_, connected, keyRefused := hub.Connection()
	require.False(t, connected)
	require.Zero(t, keyRefused)
}

func TestLoginLevelLoopClosesAConnectionThatComesAfterItsShutdown(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	conn := testnats.Connect(t, url)
	dialled := make(chan struct{})
	hub := newNATSHub(1, clock.Real())
	hub.start(func() (*nats.Conn, error) { <-dialled; return conn, nil }, func(*nats.Msg) {})
	hub.leave(func() {})
	close(dialled)
	testwait.Until(t, "the late connection to close", func() (nats.Status, bool) { return conn.Status(), conn.IsClosed() })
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
	answered := make(chan string, requests)
	hub, _ := hubOver(t, requests, func(msg *nats.Msg) { answered <- string(msg.Data) }, url, nats.SetCustomDialer(gatedDialer{gate}))
	sub, err := hub.Subscribe(natslevel.Queue(1))
	require.NoError(t, err)
	require.NoError(t, hub.RoundTrip(t.Context(), func() bool { return false }))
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
	entered, release := make(chan struct{}), make(chan struct{})
	answered := make(chan string, requests)
	hub, _ := hubOver(t, requests, func(msg *nats.Msg) {
		if string(msg.Data) == "request 0" {
			close(entered)
			<-release
		}
		answered <- string(msg.Data)
	}, url)
	sub, err := hub.Subscribe(natslevel.Queue(1))
	require.NoError(t, err)
	require.NoError(t, hub.RoundTrip(t.Context(), func() bool { return false }))
	sender := testnats.Connect(t, url)
	want := make([]string, requests)
	for index := range want {
		want[index] = fmt.Sprintf("request %d", index)
		require.NoError(t, sender.Publish(authSubject, []byte(want[index])))
	}
	testwait.Receive(t, "the first request's answer to begin", entered)
	require.NoError(t, sender.FlushWithContext(testnats.Context(t)))
	require.NoError(t, hub.RoundTrip(t.Context(), func() bool { return false }))

	require.NoError(t, sub.Refused())
	close(release)
	got := make([]string, requests)
	for index := range got {
		got[index] = testwait.Receive(t, "a request that waited", answered)
	}
	require.Equal(t, want, got)
}

func TestLoginLevelLoopKeepsTheDropsOfALeftQueue(t *testing.T) {
	t.Parallel()
	const held, waiting, dropped = 1, 1, 3
	_, url := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	entered, release := make(chan struct{}, held+waiting), make(chan struct{})
	hub, _ := hubOver(t, waiting, func(*nats.Msg) { entered <- struct{}{}; <-release }, url)
	sub, err := hub.Subscribe(natslevel.Queue(1))
	require.NoError(t, err)
	require.NoError(t, hub.RoundTrip(t.Context(), func() bool { return false }))
	sender := testnats.Connect(t, url)
	require.NoError(t, sender.Publish(authSubject, nil))
	testwait.Receive(t, "the first request's answer to begin", entered)
	for range waiting + dropped {
		require.NoError(t, sender.Publish(authSubject, nil))
	}
	require.NoError(t, sender.FlushWithContext(testnats.Context(t)))
	require.NoError(t, hub.RoundTrip(t.Context(), func() bool { return false }))
	sub.Leave()
	close(release)
	testwait.Receive(t, "the queue's reader to end", sub.(*natsSub).ended)
	require.Empty(t, hub.left())
	require.Equal(t, dropped, hub.countDropped())
}

// TestLoginLevelLoopTakesALateConnectForSilence keeps the key from a real server until its sign-in
// timeout ends the connection, so the server never judges it. The proxy keeps the client's side open after
// that: a key that is sent only then would otherwise fail in the write, and hide what the server said.
func TestLoginLevelLoopTakesALateConnectForSilence(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, "authorization { timeout: 0.2, users: [{ user: service, password: service }] }\n", nil, false)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	heard := make(chan error, 100)
	hears := func(o *nats.Options) error {
		hear := o.ReconnectErrCB
		o.ReconnectErrCB = func(conn *nats.Conn, err error) {
			hear(conn, err)
			heard <- err
		}
		return nil
	}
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
				_, _ = io.Copy(client, server)
				_ = client.(*net.TCPConn).CloseWrite()
				<-t.Context().Done()
			}()
		}
	}()
	hub, _ := hubOver(t, 1, func(*nats.Msg) {}, "nats://"+listener.Addr().String(), nats.UserInfo("service", "service"), nats.RetryOnFailedConnect(true),
		nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond), nats.IgnoreAuthErrorAbort(), nats.Timeout(time.Hour), hears)
	for range 5 {
		err := testwait.Receive(t, "the hub to hear how a try ended", heard)
		require.ErrorContains(t, err, "Authentication Timeout")
		_, connected, keyRefused := hub.Connection()
		require.False(t, connected)
		require.Zero(t, keyRefused, "the hub's silence reads as a refusal of the key: %v", err)
	}
}

// TestLoginLevelLoopReadsARefusedKeyDuringTheNextTry holds the try after a refusal open. nats.go keeps
// its connection's lock for the whole of a try, so a read of the connection would wait for its end, and
// so would the hub that takes the connection: that try begins once the hub has it.
func TestLoginLevelLoopReadsARefusedKeyDuringTheNextTry(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	next, end := make(chan struct{}), make(chan struct{})
	go func() {
		for try := range 2 {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			_, _ = io.WriteString(conn, `INFO {"server_id":"fake","version":"2.15.4","proto":1,"max_payload":1048576}`+"\r\n")
			if try == 1 {
				close(next)
				<-end
				return
			}
			_, _ = bufio.NewReader(conn).ReadString('\n')
			_, _ = io.WriteString(conn, "-ERR 'Authorization Violation'\r\n")
		}
	}()
	taken := make(chan struct{})
	hub, _ := hubOver(t, 1, func(*nats.Msg) {}, "nats://"+listener.Addr().String(), nats.RetryOnFailedConnect(true), nats.MaxReconnects(-1),
		nats.CustomReconnectDelay(func(int) time.Duration { <-taken; return 0 }), nats.IgnoreAuthErrorAbort(), nats.Timeout(time.Hour))
	close(taken)
	t.Cleanup(func() { _ = listener.Close() })
	t.Cleanup(func() { close(end) })
	testwait.Receive(t, "the try after the refusal", next)
	testwait.Until(t, "the hub to hear of the refusal", func() (time.Time, bool) {
		_, _, refused := hub.Connection()
		return refused, !refused.IsZero()
	})
	answers := make(chan loginAnswer, 1)
	go (&loginLoop{hub: hub, offered: []int{0}, now: time.Now, report: func(answer loginAnswer) {
		select {
		case answers <- answer:
		default:
		}
	}}).run(t.Context())
	answer := testwait.Receive(t, "the loop to report while the next try is open", answers)
	require.Equal(t, refusedKey, answer.refuse)
	_, _, arrived := hub.Connection()
	require.Equal(t, arrived, answer.at, "a refusal counts from its arrival, not from the loop's look at it")
}

// refusingHub is a server that refuses each queue and answers no round trip after that. Once hangUp is
// closed, it ends the connection, and it closes next as it takes another, on which it says nothing until end.
func refusingHub(t *testing.T, hangUp <-chan struct{}) (url string, next <-chan struct{}, end func()) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	second, ended := make(chan struct{}), make(chan struct{})
	end = sync.OnceFunc(func() { close(ended); _ = listener.Close() })
	t.Cleanup(end)
	go func() {
		first, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			_, _ = io.WriteString(first, `INFO {"server_id":"fake","version":"2.15.4","proto":1,"max_payload":1048576}`+"\r\n")
			refused := false
			for lines := bufio.NewScanner(first); lines.Scan(); {
				switch fields := strings.Fields(lines.Text()); {
				case len(fields) == 4 && fields[0] == "SUB":
					refused = true
					_, _ = fmt.Fprintf(first, "-ERR 'Permissions Violation for Subscription to %q using queue %q'\r\n", fields[1], fields[2])
				case len(fields) == 1 && fields[0] == "PING" && !refused:
					_, _ = io.WriteString(first, "PONG\r\n")
				}
			}
		}()
		select {
		case <-hangUp:
		case <-ended:
		}
		_ = first.Close()
		if silent, err := listener.Accept(); err == nil {
			close(second)
			<-ended
			_ = silent.Close()
		}
	}()
	return "nats://" + listener.Addr().String(), second, end
}

func TestLoginLevelLoopReadsARefusalBeforeTheRoundTripEnds(t *testing.T) {
	t.Parallel()
	url, _, _ := refusingHub(t, nil)
	told := make(chan struct{}, 10)
	hub, _ := hubOver(t, 1, func(*nats.Msg) {}, url, nats.PermissionErrOnSubscribe(true),
		nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) { told <- struct{}{} }))
	began := time.Now()
	answers := make(chan loginAnswer, 10)
	go (&loginLoop{hub: hub, offered: []int{0, 1}, now: time.Now, report: func(answer loginAnswer) {
		if answer.refuse != "" {
			answers <- answer
		}
	}}).run(t.Context())
	answer := testwait.Receive(t, "the loop to report the refusal", answers)
	require.Equal(t, refusedLevels, answer.refuse)
	require.Less(t, answer.at.Sub(began), roundTripBound, "the loop waited for the answer to its round trip")
	for range 3 {
		testwait.Receive(t, "the connection's own error handler to hear each refusal", told)
	}
}

// TestLoginLevelLoopEndsItsRoundTripWithTheConnection holds the dial after a lost connection open. nats.go
// keeps the connection's lock for the whole of a dial, and its flush takes that lock before and after its wait.
// A round trip ends with the loss only of a connection that the hub has seen, so the loss comes after that.
func TestLoginLevelLoopEndsItsRoundTripWithTheConnection(t *testing.T) {
	t.Parallel()
	hangUp := make(chan struct{})
	url, next, end := refusingHub(t, hangUp)
	hub, _ := hubOver(t, 1, func(*nats.Msg) {}, url, nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond), nats.Timeout(time.Hour))
	t.Cleanup(end)
	_, err := hub.Subscribe(natslevel.Queue(0))
	require.NoError(t, err)
	awaitConnected(t, hub)
	close(hangUp)
	testwait.Receive(t, "the dial after the loss", next)
	ended := make(chan error, 1)
	go func() { ended <- hub.RoundTrip(t.Context(), func() bool { return false }) }()
	require.ErrorIs(t, testwait.Receive(t, "the round trip to end while the next dial is open", ended), nats.ErrConnectionClosed)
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
	waited, _ := service.hub.firstTry()
	require.False(t, waited, "the start waited for the end of the service's first try, which a silent address holds for the connect timeout")
	require.ErrorIs(t, service.LoginReady(), ErrLoginPending)
	fake.Advance(loginPendingBound)
	require.NoError(t, service.LoginReady())
	require.Equal(t, LoginState{Level: noLevel}, service.LoginState())
	service.Close()
	require.Less(t, int(tried.Load()), len(settings.URLs), "the end of the service waited until each address had been tried")
}

// TestLoginLevelLoopIsReadyOnlyForTheConnectionThatItWaitedOn replaces the connection while Answering waits
// for the queues that were left on it. Each send on ended is taken by that wait and by nothing else. No login
// loop runs here to wake Answering again, so the hub hears of the whole change before Answering reads it.
func TestLoginLevelLoopIsReadyOnlyForTheConnectionThatItWaitedOn(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	hub, conn := hubOver(t, 1, func(*nats.Msg) {}, url)
	service := &Service{clock: clock.Real(), answer: &answerer{}, login: newLoginStatus(time.Now()), hub: hub}
	leaves := func(count int) []chan struct{} {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		hub.subs = map[*natsSub]struct{}{}
		ended := make([]chan struct{}, count)
		for index := range ended {
			ended[index] = make(chan struct{})
			hub.subs[&natsSub{hub: hub, leaving: true, ended: ended[index]}] = struct{}{}
		}
		return ended
	}
	answered := make(chan int, 1)
	taken := func(what string, ended ...chan struct{}) (other chan struct{}) {
		t.Helper()
		ended = append(ended, nil)
		select {
		case ended[0] <- struct{}{}:
			return ended[1]
		case ended[1] <- struct{}{}:
			return ended[0]
		case level := <-answered:
			t.Fatalf("it answered level %d before %s", level, what)
		case <-testwait.Context(t).Done():
			t.Fatalf("it never waited for %s", what)
		}
		return nil
	}

	epoch := awaitConnected(t, hub)
	first := leaves(2)
	service.login.take(loginAnswer{epoch: epoch, level: 1})
	go func() {
		level, _ := service.Answering(testwait.Context(t))
		answered <- level
	}()
	other := taken("the first connection's queues had ended", first...)
	reconnect(t, conn)
	epoch = awaitConnected(t, hub)
	second := leaves(1)
	service.login.take(loginAnswer{epoch: epoch, level: 0})
	close(other)
	taken("the second connection's queue had ended", second...)
	require.Equal(t, 0, testwait.Receive(t, "the level", answered))
}

func TestLoginLevelLoopReportsAConnectionThatCannotBeSetUp(t *testing.T) {
	t.Parallel()
	fault := errors.New("no such option")
	service := &Service{clock: clock.Real(), answer: &answerer{}, login: newLoginStatus(time.Now()), hub: newNATSHub(1, clock.Real())}
	service.hub.start(func() (*nats.Conn, error) { return nil, fault }, func(*nats.Msg) {})
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		(&loginLoop{hub: service.hub, offered: []int{0}, now: time.Now, report: service.takeLoginAnswer}).run(ctx)
	}()
	require.ErrorIs(t, service.Ready(testwait.Context(t)), fault)
	stop()
	testwait.Receive(t, "the loop to end", ended)
}
