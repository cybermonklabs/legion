//go:build unix

package topology

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTopologyAcceptedWSSReconnectSocketEndsBeforeFixtureRelease(t *testing.T) {
	token := rand.Text()
	server, _ := testnats.StartConfig(t, fmt.Sprintf(`authorization {
  users = [{user: "admin", password: %q}, {user: "service", password: %q}]
}
no_auth_user: "admin"
websocket { port: -1, no_tls: true }
`, rand.Text(), token), nil, true)
	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, server.MonitorURL()+"/varz", nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	var monitor struct {
		Websocket struct {
			Host string `json:"host"`
			Port int    `json:"port"`
		} `json:"websocket"`
	}
	err = json.NewDecoder(response.Body).Decode(&monitor)
	require.NoError(t, response.Body.Close())
	require.NoError(t, err)
	require.Positive(t, monitor.Websocket.Port)
	backend, err := url.Parse("http://" + net.JoinHostPort(monitor.Websocket.Host, fmt.Sprint(monitor.Websocket.Port)))
	require.NoError(t, err)
	secure := httptest.NewTLSServer(httputil.NewSingleHostReverseProxy(backend))
	defer secure.Close()
	roots := x509.NewCertPool()
	roots.AddCert(secure.Certificate())
	require.NotEmpty(t, secure.Certificate().IPAddresses)
	serverName := secure.Certificate().IPAddresses[0].String()
	first := testnats.StartProxy(t, strings.Replace(secure.URL, "https://", "wss://", 1))
	listener, err := testport.ListenLoopback()
	require.NoError(t, err)
	defer listener.Close()
	accepted := make(chan struct{})
	hello := make(chan byte, 1)
	ended := make(chan error, 1)
	release := make(chan struct{})
	stop := sync.OnceFunc(func() { close(release) })
	defer stop()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			ended <- err
			return
		}
		defer conn.Close()
		close(accepted)
		joined := make(chan struct{})
		defer close(joined)
		go func() {
			select {
			case <-release:
				_ = conn.Close()
			case <-joined:
			}
		}()
		var firstByte [1]byte
		if _, err := io.ReadFull(conn, firstByte[:]); err != nil {
			ended <- err
			return
		}
		hello <- firstByte[0]
		_, err = io.Copy(io.Discard, conn)
		ended <- err
	}()
	start := time.Unix(0, 0).UTC()
	clk := clocktest.New(start)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	acquired, err := awaitAdmission(ctx, clk, first.URL()+",wss://"+listener.Addr().String(), "",
		func(context.Context, bool) (string, error) { return token, nil },
		11*time.Second, start.Add(11*time.Second), io.Discard, func(options *nats.Options) error {
			options.NoRandomize = true
			options.IgnoreDiscoveredServers = true
			options.TLSConfig = &tls.Config{RootCAs: roots, ServerName: serverName}
			return nil
		}, true)
	require.NoError(t, err)
	held := &attempt{conn: acquired.conn, owner: acquired.owner, work: ctx, cancel: func(error) { cancel() }}
	defer held.close()
	clk.Advance(12 * time.Second)
	require.NoError(t, held.conn.FlushWithContext(testwait.Context(t)))
	first.Cut()
	testwait.Receive(t, "the accepted WSS attempt to dial its alternate TCP socket", accepted)
	require.Equal(t, byte(22), testwait.Receive(t, "the alternate socket to receive a TLS handshake record", hello))
	testnats.AwaitLockHeld(t, held.conn)
	closed := make(chan struct{})
	go func() {
		held.close()
		close(closed)
	}()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-closed:
	case <-timer.C:
		t.Error("accepted WSS disposal waited for the native reconnect lock")
		stop()
		testwait.Receive(t, "fixture-released disposal to return", closed)
	}
	timer.Reset(time.Second)
	select {
	case err := <-ended:
		assert.NoError(t, err)
		select {
		case <-release:
			t.Error("the alternate socket ended only after the fixture released TLS")
		default:
		}
	case <-timer.C:
		t.Error("accepted WSS disposal left its alternate TLS socket open")
		stop()
		testwait.Receive(t, "the released alternate socket to end", ended)
	}
	stop()
	testwait.Eventually(t, "the disposed WSS connection to close asynchronously", held.conn.IsClosed)
}
