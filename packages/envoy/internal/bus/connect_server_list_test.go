package bus

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
)

func TestAConnectionRedialsEachServerByTheSchemeOfItsFirstDial(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	written := func(name, kind string, der []byte) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600))
		return path
	}
	made := httptest.NewTLSServer(nil)
	made.Close()
	pair := made.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	require.NoError(t, err)
	server, _ := testnats.StartConfig(t, fmt.Sprintf(`websocket { host: "127.0.0.1", port: -1, tls { cert_file: %q, key_file: %q } }`,
		written("cert.pem", "CERTIFICATE", pair.Certificate[0]), written("key.pem", "PRIVATE KEY", key)), nil, true)
	hub := webSocketURL(t, server)

	conn, err := connectTrying(context.Background(), 1, 0, clock.Real(), newCallbackLines(slog.Default(), "server-list"), "server-list",
		[]string{hub, "second.example.invalid", "wss://third.example.invalid"}, nats.Secure(&tls.Config{InsecureSkipVerify: true}), nil,
		connectCallbacks{notConnected: func(error) {}}, nil)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	var redialled []string
	for _, server := range conn.ServerPool() {
		redialled = append(redialled, server.URL.String())
	}
	require.ElementsMatch(t, []string{hub, "ws://second.example.invalid:80", "wss://third.example.invalid:443"}, redialled)
}

func webSocketURL(t *testing.T, server *testnats.Server) string {
	t.Helper()
	response, err := http.Get(server.MonitorURL() + "/varz")
	require.NoError(t, err)
	defer response.Body.Close()
	var runs natsserver.Varz
	require.NoError(t, json.NewDecoder(response.Body).Decode(&runs))
	return fmt.Sprintf("ws://%s:%d", runs.Websocket.Host, runs.Websocket.Port)
}

func TestAServersRefusalIsNotHiddenByTheServersThatItAnnounces(t *testing.T) {
	t.Parallel()
	announced := testport.Refused(t)
	refusing := func() string {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = listener.Close() })
		go func() {
			for {
				client, err := listener.Accept()
				if err != nil {
					return
				}
				_, _ = fmt.Fprintf(client, "INFO {\"server_id\":\"EXAMPLE\",\"version\":\"2.10.0\",\"proto\":1,\"headers\":true,\"max_payload\":1048576,\"connect_urls\":[%q]}\r\n", announced)
				for in := bufio.NewScanner(client); in.Scan(); {
					if strings.HasPrefix(in.Text(), "PING") {
						_, _ = client.Write([]byte("-ERR 'Authorization Violation'\r\n"))
						break
					}
				}
				_ = client.Close()
			}
		}()
		return "nats://" + listener.Addr().String()
	}
	var refusals []error
	_, err := connectTrying(context.Background(), 1, 0, clock.Real(), newCallbackLines(slog.Default(), "announced"), "announced",
		[]string{refusing(), refusing()}, nil, nil, connectCallbacks{notConnected: func(err error) { refusals = append(refusals, err) }}, nil)
	require.Error(t, err)
	require.Len(t, refusals, 2)
	for _, refusal := range refusals {
		require.ErrorIs(t, refusal, nats.ErrAuthorization)
	}
}
