//go:build natslive

package core_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestACalloutAnswerInsideTheRenderedTimeoutAdmitsTheClient(t *testing.T) {
	t.Parallel()
	rig := newCalloutRig(t, false)
	server := startRelease(t, rig.render(t, true), "")
	ctx := testwait.Context(t)
	var settings struct {
		AuthTimeout float64 `json:"auth_timeout"`
	}
	readNATSMonitor(t, ctx, server.MonitorURL, "/varz", &settings)
	require.Equal(t, 2.0, settings.AuthTimeout, "authorization timeout in seconds")

	service, _ := connect(t, server.URL, rig.serviceSeed)
	requests, err := service.SubscribeSync(calloutSubject)
	require.NoError(t, err)
	require.NoError(t, service.FlushWithContext(ctx))

	for _, answer := range []bool{true, false} {
		name := "without an answer"
		if answer {
			name = "with an answer"
		}
		t.Run(name, func(t *testing.T) {
			done := make(chan error, 1)
			go func() {
				conn, err := testnats.ConnectSeed(t, server.URL, "", natsgo.Token(sessionToken))
				if conn != nil {
					conn.Close()
				}
				done <- err
			}()
			msg, err := requests.NextMsgWithContext(ctx)
			require.NoError(t, err, "the broker must send the client to the callout")
			if answer {
				response, err := rig.prepareAnswer(msg)
				require.NoError(t, err)
				require.NoError(t, msg.Respond(response))
			}
			result := testwait.Receive(t, "the broker's verdict on the client's connection", done)
			if answer {
				require.NoError(t, result)
			} else {
				require.ErrorIs(t, result, natsgo.ErrAuthorization)
			}
		})
	}
}

func TestCalloutTimeoutReloadKeepsExistingConnection(t *testing.T) {
	t.Parallel()
	rig := newCalloutRig(t, false)
	rendered := rig.render(t, true)
	require.Contains(t, rendered, "  timeout: 2\n")
	before := strings.Replace(rendered, "  timeout: 2\n", "", 1)
	server := startRelease(t, before, "")
	conn, err := testnats.ConnectSeed(t, server.URL, rig.serviceSeed, natsgo.NoReconnect())
	require.NoError(t, err)
	defer conn.Close()
	clientID, err := conn.GetClientID()
	require.NoError(t, err)
	type varz struct {
		Start          time.Time `json:"start"`
		ConfigLoadTime time.Time `json:"config_load_time"`
		AuthTimeout    float64   `json:"auth_timeout"`
		WriteDeadline  int64     `json:"write_deadline"`
	}
	ctx := testwait.Context(t)
	var initial varz
	readNATSMonitor(t, ctx, server.MonitorURL, "/varz", &initial)
	require.Equal(t, 2.0, initial.AuthTimeout)
	var configPath string
	for i, arg := range server.Cmd.Args {
		if arg == "-c" && i+1 < len(server.Cmd.Args) {
			configPath = server.Cmd.Args[i+1]
			break
		}
	}
	require.NotEmpty(t, configPath)
	require.NoError(t, os.WriteFile(configPath, []byte(rendered), 0o600))
	require.NoError(t, server.Cmd.Process.Signal(syscall.SIGHUP))
	testwait.Until(t, "the same server to reload the explicit authorization timeout", func() (time.Time, bool) {
		var current varz
		readNATSMonitor(t, ctx, server.MonitorURL, "/varz", &current)
		return current.ConfigLoadTime, current.ConfigLoadTime.After(initial.ConfigLoadTime)
	})
	var reloaded varz
	readNATSMonitor(t, ctx, server.MonitorURL, "/varz", &reloaded)
	require.Equal(t, initial.Start, reloaded.Start)
	require.Equal(t, 2.0, reloaded.AuthTimeout)
	require.Equal(t, int64(10*time.Second), reloaded.WriteDeadline)
	require.NoError(t, conn.FlushWithContext(ctx))
	require.True(t, conn.IsConnected())
	require.Zero(t, conn.Stats().Reconnects)
	afterID, err := conn.GetClientID()
	require.NoError(t, err)
	require.Equal(t, clientID, afterID)
}

func TestCalloutTimeoutWithTLSKeepsTwoSeconds(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		DNSNames:     []string{"localhost"},
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	cert, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	private, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	certPath, keyPath := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	require.NoError(t, os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), 0o600))
	require.NoError(t, os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: private}), 0o600))
	rig := newCalloutRig(t, false)
	rendered := rig.render(t, true)
	require.Contains(t, rendered, "  timeout: 2\n")
	tls := fmt.Sprintf("\ntls {cert_file: %q, key_file: %q, timeout: 2}\n", certPath, keyPath)
	for _, row := range []struct {
		name   string
		config string
		want   float64
	}{
		{"implicit", strings.Replace(rendered, "  timeout: 2\n", "", 1), 3},
		{"explicit", rendered, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			server := startRelease(t, row.config+tls, "")
			var settings struct {
				AuthTimeout float64 `json:"auth_timeout"`
			}
			readNATSMonitor(t, testwait.Context(t), server.MonitorURL, "/varz", &settings)
			require.Equal(t, row.want, settings.AuthTimeout)
		})
	}
}
