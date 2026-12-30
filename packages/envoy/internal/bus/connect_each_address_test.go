package bus

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testsocks5"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsconn"
)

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
	conn, err := Dial("service", urls, func(string) (string, bool) { return "", false }, WithConnectInBackground(), WithPromptReconnect(),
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
	_, accepting := testnats.StartConfig(t, "authorization { users: [{ user: service, password: service }] }\n", nil, false)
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

func TestAConnectWithNoFirstRoundLeavesEachTryToTheBackground(t *testing.T) {
	t.Parallel()
	_, accepting := testnats.StartConfig(t, "authorization { users: [{ user: service, password: service }] }\n", nil, false)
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
			environment = func(string) (string, bool) { return "", false }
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
				WithConnectInBackground(), WithFirstRound(false), WithCredential(nats.UserInfo("service", "service"), nil),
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

// Each address before the last one holds its try for the whole connect timeout, on a test clock.
func TestAConnectInTheBackgroundHoldsItsCallerForThreeSilentAddressesAtMost(t *testing.T) {
	t.Parallel()
	_, accepting := testnats.StartConfig(t, "authorization { users: [{ user: service, password: service }] }\n", nil, false)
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
			conn, err := Dial("service", append(urls, accepting), func(string) (string, bool) { return "", false }, options...)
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
