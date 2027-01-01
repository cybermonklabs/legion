package bus

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testsocks5"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsconn"
)

func noEnvironment(string) (string, bool) { return "", false }

func startAccepting(t *testing.T) (address string) {
	t.Helper()
	_, address = testnats.StartConfig(t, "authorization { users: [{ user: service, password: service }] }\n", nil, false)
	return address
}

func serverName(index int) string { return fmt.Sprintf("server %d", index) }

func fakeServers(t *testing.T, kinds ...string) (urls []string, dialled func() []string) {
	t.Helper()
	return fakeServersHeld(t, func() {}, kinds...)
}

func fakeServersHeld(t *testing.T, hold func(), kinds ...string) (urls []string, dialled func() []string) {
	t.Helper()
	var mu sync.Mutex
	var order []string
	var advertised string
	for index, kind := range append([]string{"advertised"}, kinds...) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = listener.Close() })
		if kind == "advertised" {
			advertised = listener.Addr().String()
		} else {
			urls = append(urls, "nats://"+listener.Addr().String())
		}
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				mu.Lock()
				order = append(order, serverName(index))
				mu.Unlock()
				hold()
				if kind == "refuses" {
					_, _ = fmt.Fprintf(conn, `INFO {"server_id":"fake","version":"2.15.4","proto":1,"max_payload":1048576,"connect_urls":["%s"]}`+"\r\n", advertised)
					_, _ = conn.Read(make([]byte, 4096))
					_, _ = io.WriteString(conn, "-ERR 'Authorization Violation'\r\n")
				}
				_ = conn.Close()
			}
		}()
	}
	return urls, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(order)
	}
}

func dialForChanges(t *testing.T, urls []string) (conn *nats.Conn, changes <-chan error) {
	t.Helper()
	heard := make(chan error, 1000)
	conn, err := Dial("service", urls, noEnvironment, WithConnectInBackground(), WithPromptReconnect(),
		WithCredential(nats.UserInfo("service", "service"), nil), WithLogger(slog.New(slog.DiscardHandler)),
		WithConnectionChanges(func(_ bool, err error) { heard <- err }))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn, heard
}

func TestConnectionChangesTellEachAddressesOwnError(t *testing.T) {
	t.Parallel()
	for _, kinds := range [][]string{
		{"refuses"},
		{"refuses", "ends"}, {"ends", "refuses"},
		{"refuses", "ends", "ends"}, {"ends", "refuses", "ends"}, {"ends", "ends", "refuses"}, {"refuses", "ends", "refuses"},
	} {
		t.Run(strings.Join(kinds, ","), func(t *testing.T) {
			t.Parallel()
			urls, dialled := fakeServers(t, kinds...)
			_, changes := dialForChanges(t, urls)
			var want []string
			for round := range 2 {
				for index, kind := range kinds {
					err := testwait.Receive(t, "the next try's error", changes)
					require.Error(t, err)
					require.NotErrorIs(t, err, errNotDialled)
					require.Equal(t, kind == "refuses", errors.Is(err, nats.ErrAuthorization), "round %d, address %d: %v", round, index, err)
					want = append(want, serverName(index+1))
				}
			}
			got := dialled()
			require.GreaterOrEqual(t, len(got), len(want))
			require.Equal(t, want, got[:len(want)], "each address is dialled in the order of the list, and once in each round")
		})
	}
}

// TestConnectionChangesReadAShortAddressAsNATSDoes gives the second address no scheme. nats.go reads such an
// address by the kind of the list's first one, and asks each server for TLS where one is written wss:// or tls://.
func TestConnectionChangesReadAShortAddressAsNATSDoes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ first, firstRead, secondRead string }{
		{"ws://", "ws://", "ws://"}, {"wss://", "wss://", "wss://"}, {"tls://", "tls://", "nats://"},
		{"nats://", "nats://", "nats://"}, {"", "nats://", "nats://"},
	} {
		t.Run(row.first, func(t *testing.T) {
			t.Parallel()
			urls, dialled := fakeServers(t, "ends", "ends")
			first, second := strings.TrimPrefix(urls[0], "nats://"), strings.TrimPrefix(urls[1], "nats://")
			conn, changes := dialForChanges(t, []string{row.first + first, second})
			for range urls {
				require.Error(t, testwait.Receive(t, "a try's error", changes))
			}
			require.Equal(t, []string{serverName(1), serverName(2)}, dialled()[:2])
			var read []string
			for _, server := range conn.ServerPool() {
				read = append(read, server.URL.String())
			}
			require.ElementsMatch(t, []string{row.firstRead + first, row.secondRead + second}, read)
		})
	}
}

func TestConnectionChangesTellOfTheFirstAddressThatAccepts(t *testing.T) {
	t.Parallel()
	accepting := startAccepting(t)
	for _, kinds := range [][]string{nil, {"refuses"}, {"ends", "refuses"}} {
		t.Run(strings.Join(append(slices.Clone(kinds), "accepts"), ","), func(t *testing.T) {
			t.Parallel()
			urls, _ := fakeServers(t, kinds...)
			after, _ := fakeServers(t, "ends")
			_, changes := dialForChanges(t, slices.Concat(urls, []string{accepting}, after))
			for range kinds {
				require.Error(t, testwait.Receive(t, "a try's error", changes))
			}
			require.NoError(t, testwait.Receive(t, "the connection", changes))
		})
	}
}

func TestConnectionChangesLeaveTheBussOwnCallbacks(t *testing.T) {
	t.Parallel()
	var called []string
	failure := func(name string) nats.ConnErrHandler {
		return func(*nats.Conn, error) { called = append(called, name) }
	}
	success := func(name string) nats.ConnHandler { return func(*nats.Conn) { called = append(called, name) } }
	options := nats.Options{
		DisconnectedErrCB: failure("disconnected"), ReconnectErrCB: failure("retry failed"),
		ConnectedCB: success("connected"), ReconnectedCB: success("reconnected"),
	}
	require.NoError(t, connectionChanges(func(up bool, err error) {
		if up {
			called = append(called, "up")
		} else {
			called = append(called, "down: "+err.Error())
		}
	})(&options))
	options.ConnectedCB(nil)
	options.DisconnectedErrCB(nil, nats.ErrStaleConnection)
	options.ReconnectErrCB(nil, nats.ErrAuthorization)
	options.ReconnectedCB(nil)
	require.Equal(t, []string{"up", "connected", "down: " + nats.ErrStaleConnection.Error(), "disconnected",
		"down: " + nats.ErrAuthorization.Error(), "retry failed", "up", "reconnected"}, called)
}

func TestAConnectAfterOneThatIsDownLeavesEachTryToTheBackground(t *testing.T) {
	t.Parallel()
	accepting := startAccepting(t)
	for _, row := range []struct {
		name      string
		ends      int
		noAddress bool
	}{
		{name: "one address"},
		{name: "two addresses, and the first ends each connection", ends: 1},
		{name: "no address, so nats.go takes its default one", noAddress: true},
	} {
		prepare := func(t *testing.T) (urls []string, environment func(string) (string, bool), redial func(), options []DialOption, logged *logtest.Buffer) {
			t.Helper()
			held := make(chan struct{})
			redial = sync.OnceFunc(func() { close(held) })
			t.Cleanup(redial)
			urls, _ = fakeServers(t, slices.Repeat([]string{"ends"}, row.ends)...)
			urls = append(urls, accepting)
			environment = noEnvironment
			if row.noAddress {
				server, err := url.Parse(accepting)
				require.NoError(t, err)
				settings := map[string]string{SOCKS5ProxyEnvVar: testsocks5.Start(t, server.Host).Addr, AllowRemoteEnvVar: "1"}
				urls, environment = nil, func(key string) (string, bool) {
					value, set := settings[key]
					return value, set
				}
			}
			logged = &logtest.Buffer{}
			return urls, environment, redial, []DialOption{
				WithConnectInBackground(), new(StartTries).After(new(Client)), WithCredential(nats.UserInfo("service", "service"), nil),
				WithLogger(slog.New(slog.NewTextHandler(logged, nil))),
				WithRedialWait(func(int, time.Duration) time.Duration { <-held; return 0 }),
			}, logged
		}
		t.Run("Dial/"+row.name, func(t *testing.T) {
			t.Parallel()
			urls, environment, redial, options, _ := prepare(t)
			changes := make(chan error, 1000)
			conn, err := Dial("service", urls, environment,
				append(options, WithConnectionChanges(func(_ bool, err error) { changes <- err }))...)
			require.NoError(t, err)
			t.Cleanup(conn.Close)
			require.False(t, conn.IsConnected(), "the connect tried a server before it returned")
			redial()
			for range row.ends {
				err := testwait.Receive(t, "the error of the server that ends each connection", changes)
				require.Error(t, err)
				require.NotErrorIs(t, err, errNotDialled)
			}
			require.NoError(t, testwait.Receive(t, "the connection", changes))
		})
		t.Run("Connect/"+row.name, func(t *testing.T) {
			t.Parallel()
			urls, environment, redial, options, logged := prepare(t)
			connectOptions := []ConnectOption{WithName("service"), WithEnvironment(environment)}
			for _, option := range options {
				connectOptions = append(connectOptions, option)
			}
			client, err := Connect(urls, connectOptions...)
			require.NoError(t, err)
			t.Cleanup(client.Close)
			require.False(t, client.Conn.IsConnected(), "the connect tried a server before it returned")
			redial()
			logtest.AwaitLogged(t, logged, "the connection", "envoy nats connected")
			require.Equal(t, row.ends, strings.Count(logged.String(), "envoy nats reconnect attempt failed"), "the lines:\n%s", logged)
		})
	}
}

func TestATryThatTheStartsLimitRefusesIsOneOfTheSkipped(t *testing.T) {
	t.Parallel()
	startClock := clocktest.New(time.Now())
	tries := &StartTries{Clock: startClock}
	require.False(t, tries.over())
	startClock.Advance(firstRoundBound)
	var waits atomic.Int64
	held := make(chan struct{})
	redial := sync.OnceFunc(func() { close(held) })
	t.Cleanup(redial)
	conn, err := Dial("service", []string{startAccepting(t)}, noEnvironment, WithConnectInBackground(), tries.After(new(Client)),
		WithCredential(nats.UserInfo("service", "service"), nil), WithLogger(slog.New(slog.DiscardHandler)),
		WithRedialWait(func(int, time.Duration) time.Duration { waits.Add(1); <-held; return 0 }))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	redial()
	testwait.Eventually(t, "the connection", conn.IsConnected)
	require.EqualValues(t, 1, waits.Load(), "the waits of the background before the connection, where its first round tries the server")
}

// Each address before the last one holds its try for the whole connect timeout, on a test clock.
func TestAConnectInTheBackgroundHoldsItsCallerForThreeSilentAddressesAtMost(t *testing.T) {
	t.Parallel()
	accepting := startAccepting(t)
	for _, row := range []struct {
		name       string
		silent     int
		background bool
		connected  bool
	}{
		{"the third address is tried first", 2, true, true},
		{"the fourth address is left to the background", 3, true, false},
		{"a connect with no background tries the fourth", 3, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dialClock := clocktest.New(time.Now())
			urls, dialled := fakeServersHeld(t, func() { dialClock.Advance(connectTimeout) }, slices.Repeat([]string{"ends"}, row.silent)...)
			held := make(chan struct{})
			redial := sync.OnceFunc(func() { close(held) })
			t.Cleanup(redial)
			logged := &logtest.Buffer{}
			options := []DialOption{
				WithDialClock(dialClock), WithCredential(nats.UserInfo("service", "service"), nil),
				WithLogger(slog.New(slog.NewTextHandler(logged, nil))),
				WithRedialWait(func(int, time.Duration) time.Duration { <-held; return 0 }),
			}
			if row.background {
				options = append(options, WithConnectInBackground())
			}
			conn, err := Dial("service", append(urls, accepting), noEnvironment, options...)
			require.NoError(t, err)
			t.Cleanup(conn.Close)
			require.Equal(t, row.connected, conn.IsConnected(), "connected once the connect returned, after the tries of %v", dialled())
			redial()
			testwait.Until(t, "the connection to the address that answers", func() (string, bool) {
				return conn.Status().String(), conn.IsConnected()
			})
			require.NotContains(t, logged.String(), natsconn.ConnectionUnprinted, "a line names an address that was left out as a failed try")
		})
	}
}

func relayWhile(t *testing.T, server string, admit func() bool) (address string) {
	t.Helper()
	upstream, err := url.Parse(server)
	require.NoError(t, err)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			if !admit() {
				_ = client.Close()
				continue
			}
			hub, err := net.Dial("tcp", upstream.Host)
			if err != nil {
				_ = client.Close()
				continue
			}
			for _, way := range [][2]net.Conn{{client, hub}, {hub, client}} {
				go func() {
					_, _ = io.Copy(way[0], way[1])
					_ = way[0].Close()
					_ = way[1].Close()
				}()
			}
		}
	}()
	return "nats://" + listener.Addr().String()
}

type dialContextFunc func(ctx context.Context, network, address string) (net.Conn, error)

func (dial dialContextFunc) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return dial(ctx, network, address)
}

type pipeWhoseEmptyWritesReturn struct{ net.Conn }

func (c pipeWhoseEmptyWritesReturn) Write(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	return c.Conn.Write(b)
}

func answersPlainly(server net.Conn, slow time.Duration) bool {
	time.Sleep(slow)
	_, _ = io.WriteString(server, `INFO {"server_id":"slow","version":"2.15.4","proto":1,"max_payload":1048576}`+"\r\n")
	said := bufio.NewScanner(server)
	return said.Scan() && strings.HasPrefix(said.Text(), "CONNECT ")
}

func answersAWebSocket(server net.Conn, slow time.Duration) bool {
	if _, err := http.ReadRequest(bufio.NewReader(server)); err != nil {
		return false
	}
	time.Sleep(slow)
	_, err := io.WriteString(server, "HTTP/1.1 503 Service Unavailable\r\nContent-Length: 0\r\n\r\n")
	return err == nil
}

// The server ends each connection once it has answered. A connection that comes up in this bubble
// would leave a timer of the bubble in nats.go's timer pool, which the process's other connections share.
// Close waits for the lock that a try holds through its handshake, and the bubble's clock stands still while a goroutine
// waits for a lock, so the last try ends before the connection closes.
func TestATryOfTheFirstRoundLastsTheConnectTimeoutAndTheBackgroundHearsASlowServerOut(t *testing.T) {
	t.Parallel()
	const slow = 4 * time.Second
	for address, answers := range map[string]func(net.Conn, time.Duration) bool{
		"nats://slow:4222": answersPlainly, "ws://slow:4222": answersAWebSocket,
	} {
		t.Run(address, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var heardOut atomic.Int64
				var over atomic.Bool
				slowly := dialContextFunc(func(context.Context, string, string) (net.Conn, error) {
					if over.Load() {
						return nil, net.ErrClosed
					}
					time.Sleep(slow)
					client, server := net.Pipe()
					go func() {
						defer func() { _ = server.Close() }()
						if answers(server, slow) {
							heardOut.Add(1)
						}
					}()
					return pipeWhoseEmptyWritesReturn{client}, nil
				})
				began := time.Now()
				conn, err := connectTrying(t.Context(), 1, 0, clock.Real(), newCallbackLines(slog.New(slog.DiscardHandler), "slow"), "slow",
					[]string{address}, func(o *nats.Options) error { o.RetryOnFailedConnect = true; return nil },
					&socks5Dialer{proxy: slowly, timeout: connectTimeout, lastErr: new(atomic.Pointer[error])}, connectCallbacks{}, nil)
				require.NoError(t, err)
				defer func() {
					over.Store(true)
					time.Sleep(3 * slow)
					conn.Close()
				}()
				require.Equal(t, connectTimeout, time.Since(began), "how long the first round held its caller")
				require.Zero(t, heardOut.Load(), "the first round's try heard the server out")
				time.Sleep(time.Minute)
				require.Positive(t, heardOut.Load(), "the background did not hear out a server that takes %v for its connection and %v for its answer", slow, slow)
			})
		})
	}
}

const startConnectionsAfterTheFirst = 6

func connectFirstOfAStart(t *testing.T, tries *StartTries, urls ...string) *Client {
	t.Helper()
	first, err := Connect(urls, WithName("first"), WithEnvironment(noEnvironment), WithConnectInBackground(), tries.First(),
		WithCredential(nats.UserInfo("service", "service"), nil), WithLogger(slog.New(slog.DiscardHandler)))
	require.NoError(t, err)
	t.Cleanup(first.Close)
	testwait.Eventually(t, "the first connection to be up", first.Connected)
	return first
}

func dialAfter(t *testing.T, tries *StartTries, first *Client, urls []string, options ...DialOption) *nats.Conn {
	t.Helper()
	conn, err := Dial("later", urls, noEnvironment, append(options, WithConnectInBackground(), tries.After(first),
		WithCredential(nats.UserInfo("service", "service"), nil), WithLogger(slog.New(slog.DiscardHandler)))...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

func TestEachLaterConnectionOfAStartBeginsAtTheServerTheFirstIsOn(t *testing.T) {
	t.Parallel()
	accepting := startAccepting(t)
	startClock := clocktest.New(time.Now())
	silent, dialled := fakeServersHeld(t, func() { startClock.Advance(connectTimeout) }, "ends")
	urls := append(silent, accepting)
	tries := &StartTries{Clock: startClock}
	first := connectFirstOfAStart(t, tries, urls...)
	for range startConnectionsAfterTheFirst {
		require.True(t, dialAfter(t, tries, first, urls).IsConnected(), "a later connection was not up once its connect returned")
	}
	require.True(t, dialAfter(t, tries, first, urls, WithConnectionChanges(func(bool, error) {})).IsConnected(),
		"a later connection that tells of its changes was not up once its connect returned")
	startClock.Advance(firstRoundBound)
	conn := dialAfter(t, tries, first, urls)
	testwait.Eventually(t, "the connection that the start left to the background to be up", conn.IsConnected)
	require.Equal(t, []string{serverName(1)}, dialled(), "the tries of the address that answers nothing, where the first connection's is the only one")
}

func TestTheConnectionsOfOneStartShareTheBoundOfTheirFirstTries(t *testing.T) {
	t.Parallel()
	accepting := startAccepting(t)
	for _, row := range []struct {
		name         string
		first, later time.Duration
		dropsLater   bool
		connected    int
		tried        []time.Duration
	}{
		{"each later connection is dropped after 5 s", 0, connectTimeout, true, 0,
			[]time.Duration{0, 0, 5 * time.Second, 10 * time.Second}},
		{"each try connects after 4 s", 4 * time.Second, 4 * time.Second, false, 2,
			[]time.Duration{0, 4 * time.Second, 8 * time.Second}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			began := time.Now()
			startClock := clocktest.New(began)
			var mu sync.Mutex
			var tried []time.Duration
			started := false
			address := relayWhile(t, accepting, func() bool {
				mu.Lock()
				defer mu.Unlock()
				if started {
					return true
				}
				tried = append(tried, startClock.Now().Sub(began))
				if len(tried) == 1 {
					startClock.Advance(row.first)
					return true
				}
				startClock.Advance(row.later)
				return !row.dropsLater
			})
			held := make(chan struct{})
			redial := sync.OnceFunc(func() { close(held) })
			t.Cleanup(redial)
			tries := &StartTries{Clock: startClock}
			first := connectFirstOfAStart(t, tries, address)
			var later []*nats.Conn
			connected := 0
			for range startConnectionsAfterTheFirst {
				conn := dialAfter(t, tries, first, []string{address}, WithRedialWait(func(int, time.Duration) time.Duration { <-held; return 0 }))
				if conn.IsConnected() {
					connected++
				}
				later = append(later, conn)
			}
			mu.Lock()
			started = true
			mu.Unlock()
			require.Equal(t, row.tried, tried, "when the start began each try, from its first one")
			require.Equal(t, row.connected, connected, "the later connections that were up once their connects returned")
			redial()
			for _, conn := range later {
				testwait.Eventually(t, "each later connection to be up once the server takes connections", conn.IsConnected)
			}
		})
	}
}
