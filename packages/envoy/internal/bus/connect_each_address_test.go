package bus

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func serverName(index int) string { return fmt.Sprintf("server %d", index) }

func fakeServers(t *testing.T, kinds ...string) (urls []string, dialled func() []string) {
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

func dialForChanges(t *testing.T, urls []string) (changes <-chan error) {
	t.Helper()
	heard := make(chan error, 1000)
	conn, err := Dial("service", urls, func(string) (string, bool) { return "", false }, WithConnectInBackground(), WithPromptReconnect(),
		WithCredential(nats.UserInfo("service", "service"), nil), WithLogger(slog.New(slog.DiscardHandler)),
		WithConnectionChanges(func(_ bool, err error) { heard <- err }))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return heard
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
			changes := dialForChanges(t, urls)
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

func TestConnectionChangesTellOfTheFirstAddressThatAccepts(t *testing.T) {
	t.Parallel()
	_, accepting := testnats.StartConfig(t, "authorization { users: [{ user: service, password: service }] }\n", nil, false)
	for _, kinds := range [][]string{nil, {"refuses"}, {"ends", "refuses"}} {
		t.Run(strings.Join(append(slices.Clone(kinds), "accepts"), ","), func(t *testing.T) {
			t.Parallel()
			urls, _ := fakeServers(t, kinds...)
			after, _ := fakeServers(t, "ends")
			changes := dialForChanges(t, slices.Concat(urls, []string{accepting}, after))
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
