package bus

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testnats"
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
	hub := "ws" + server.NATSServer().WebsocketURL()[len("wss"):]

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
