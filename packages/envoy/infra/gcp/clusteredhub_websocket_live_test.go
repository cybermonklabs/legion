//go:build natslive

package gcp_test

import (
	"bufio"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/nats-io/nats-server/v2/conf"
	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func websocketConfig(t *testing.T, r *clusteredHubRender) map[string]any {
	t.Helper()
	require.Contains(t, r.natsConf, "include auth.conf;")
	text := strings.ReplaceAll(r.natsConf, "include auth.conf;", "")
	text = strings.ReplaceAll(text, "$SERVER_NAME", `"test-hub"`)
	parsed, err := conf.Parse(text)
	require.NoError(t, err)
	ws, ok := parsed["websocket"].(map[string]any)
	require.True(t, ok, "Helm rendered no websocket block")
	return ws
}

func websocketOptions(t *testing.T, auth string, ws map[string]any, certDir string) *natsserver.Options {
	t.Helper()
	ws = mapsCloneWebsocket(ws)
	tlsConfig := ws["tls"].(map[string]any)
	tlsConfig["cert_file"] = filepath.Join(certDir, "tls.crt")
	tlsConfig["key_file"] = filepath.Join(certDir, "tls.key")
	ws["port"] = -1
	encoded, err := json.Marshal(ws)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "nats.conf")
	require.NoError(t, os.WriteFile(path, []byte(auth+"\nwebsocket: "+string(encoded)+"\n"), 0o600))
	opts, err := natsserver.ProcessConfigFile(path)
	require.NoError(t, err)
	host := testport.LoopbackIP().String()
	opts.Host, opts.Websocket.Host, opts.HTTPHost = host, host, host
	opts.Port, opts.Websocket.Port, opts.HTTPPort = -1, -1, -1
	opts.NoSigs = true
	opts.DisableShortFirstPing = true
	return opts
}

func websocketServer(t *testing.T, auth string, ws map[string]any, certDir string, configure ...func(*natsserver.Options)) *natsserver.Server {
	t.Helper()
	opts := websocketOptions(t, auth, ws, certDir)
	for _, configureOptions := range configure {
		configureOptions(opts)
	}
	server, err := natsserver.NewServer(opts)
	require.NoError(t, err)
	go server.Start()
	t.Cleanup(func() { server.Shutdown(); server.WaitForShutdown() })
	require.True(t, server.ReadyForConnections(testwait.UntilGiveUp(t)), "NATS did not start")
	return server
}

func mapsCloneWebsocket(ws map[string]any) map[string]any {
	out := make(map[string]any, len(ws))
	for k, v := range ws {
		out[k] = v
	}
	if tlsConfig, ok := ws["tls"].(map[string]any); ok {
		copy := make(map[string]any, len(tlsConfig))
		for k, v := range tlsConfig {
			copy[k] = v
		}
		out["tls"] = copy
	}
	return out
}

func requireAuthFailure(t *testing.T, server *natsserver.Server, name, kind string, err error, what string) {
	t.Helper()
	require.Error(t, err, what)
	testwait.Until(t, fmt.Sprintf("the server's recorded authentication failure for %s", what), func() (any, bool) {
		closed, err := server.Connz(&natsserver.ConnzOptions{State: natsserver.ConnClosed})
		if err != nil {
			return err, false
		}
		seen := make([]string, 0, len(closed.Conns))
		for _, entry := range closed.Conns {
			if entry.Name == name && (kind == "" || entry.Type == kind) && entry.Reason == "Authentication Failure" {
				return entry, true
			}
			seen = append(seen, fmt.Sprintf("%s/%s: %s", entry.Name, entry.Type, entry.Reason))
		}
		return seen, false
	})
}

func websocketArgs(t *testing.T, keys testnats.CalloutKeys, staticKey, fallbackKey string) *gcp.ClusteredNatsHubArgs {
	t.Helper()
	args := withoutTailnet(clusteredArgs())
	service := authServiceUser()
	service.NKey = keys.ServicePublic
	args.Users = []gcp.NATSUserArgs{service, {Name: "example-static", NKey: staticKey, Permissions: &gcp.PermissionsArgs{
		Publish: nats.RulesArgs{Allow: []string{">"}}, Subscribe: nats.RulesArgs{Allow: []string{">"}},
	}}}
	args.SessionUser = &gcp.SessionUserArgs{Name: "example-sessions", NKey: fallbackKey}
	args.AuthCallout = &nats.AuthCalloutArgs{Issuer: keys.IssuerPublic, XKey: keys.XKeyPublic, ServiceUser: service.Name}
	require.NoError(t, json.Unmarshal([]byte(`{"websocket":{"hostname":"nats.internal.example","tlsSecretName":"nats-websocket-tls"}}`), args))
	return args
}

func websocketTLS(t *testing.T) (string, *tls.Config) {
	t.Helper()
	dir := t.TempDir()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "nats.internal.example"},
		DNSNames:     []string{"nats.internal.example"},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		IsCA:         true, BasicConstraintsValid: true,
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tls.crt"), certPEM, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tls.key"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600))
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(certPEM))
	return dir, &tls.Config{RootCAs: roots, ServerName: "nats.internal.example", MinVersion: tls.VersionTLS12}
}

func TestClusteredNatsHubWebsocketIdleHandshakeBound(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	_, staticKey := testnats.User(t)
	_, fallbackKey := testnats.User(t)
	args := websocketArgs(t, keys, staticKey, fallbackKey)
	r := renderClusteredHubArgs(t, liveHubKeys{}, args)
	certDir, _ := websocketTLS(t)
	server := websocketServer(t, r.authConf, websocketConfig(t, r), certDir)
	varz, err := server.Varz(nil)
	require.NoError(t, err)
	require.Equal(t, 2*time.Second, varz.Websocket.HandshakeTimeout, "the rendered hub's websocket handshake_timeout")
	require.EqualValues(t, 2, varz.AuthTimeout, "the running hub's authorization timeout after defaults")
	logged := &serverErrors{}
	server.SetLogger(logged, false, false)

	address, err := url.Parse(server.WebsocketURL())
	require.NoError(t, err)
	conn, err := (&net.Dialer{}).DialContext(testwait.Context(t), "tcp", address.Host)
	require.NoError(t, err)
	defer conn.Close()
	if giveUp, bounded := testwait.GiveUpAt(t); bounded {
		require.NoError(t, conn.SetReadDeadline(giveUp))
	}
	start := time.Now()
	_, err = conn.Read(make([]byte, 1))
	elapsed := time.Since(start)
	t.Logf("idle TLS handshake ended after %s: %v", elapsed, err)
	require.Error(t, err)
	if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		t.Fatalf("server left an incomplete TLS handshake open for %s, until the test's give-up", elapsed)
	}
	from := "websocket: TLS handshake error from " + conn.LocalAddr().String() + ": "
	testwait.Next(t, "the server's line that its handshake bound closed "+conn.LocalAddr().String(), &logged.Stream, func(line string) bool {
		return strings.HasPrefix(line, from) && strings.HasSuffix(line, "i/o timeout")
	})

	tcpAddress, err := url.Parse(server.ClientURL())
	require.NoError(t, err)
	silent, err := (&net.Dialer{}).DialContext(testwait.Context(t), "tcp", tcpAddress.Host)
	require.NoError(t, err)
	defer silent.Close()
	if giveUp, bounded := testwait.GiveUpAt(t); bounded {
		require.NoError(t, silent.SetReadDeadline(giveUp))
	}
	reader := bufio.NewReader(silent)
	info, err := reader.ReadString('\n')
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(info, "INFO "), "the silent TCP client must reach the NATS protocol")
	refused, err := reader.ReadString('\n')
	require.NoError(t, err, "the hub must refuse before the test's read deadline")
	require.Equal(t, "-ERR 'Authentication Timeout'\r\n", refused)
	_, err = reader.ReadByte()
	require.ErrorIs(t, err, io.EOF, "the hub must close after refusing the silent TCP client's CONNECT")
}

type serverErrors struct {
	testwait.Stream[string]
}

func (l *serverErrors) Errorf(format string, v ...any) {
	l.Add(strings.TrimSuffix(fmt.Sprintf(format, v...), "\n"))
}

func (l *serverErrors) Noticef(string, ...any) {}
func (l *serverErrors) Warnf(string, ...any)   {}
func (l *serverErrors) Fatalf(string, ...any)  {}
func (l *serverErrors) Debugf(string, ...any)  {}
func (l *serverErrors) Tracef(string, ...any)  {}

func TestClusteredNatsHubWebsocketTLSAndCallout(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	staticSeed, staticKey := testnats.User(t)
	_, fallbackKey := testnats.User(t)
	args := websocketArgs(t, keys, staticKey, fallbackKey)
	r := renderClusteredHubArgs(t, liveHubKeys{}, args)
	ws := websocketConfig(t, r)
	require.Equal(t, "nats.internal.example:443", ws["advertise"])
	require.Equal(t, fallbackKey, ws["no_auth_user"])
	require.EqualValues(t, 8080, ws["port"])
	require.NotContains(t, ws, "no_tls")

	service := r.one(t, "Service", args.ServiceName)
	ports := dig(t, service, "spec", "ports").([]any)
	portNames := map[string]int{}
	for _, p := range ports {
		portNames[dig(t, p, "name").(string)] = int(dig(t, p, "port").(int))
	}
	require.Equal(t, map[string]int{"nats": 4222, "websocket": 8080}, portNames)
	pod := dig(t, r.one(t, "StatefulSet", args.Name), "spec", "template")
	var certificateVolume bool
	for _, volume := range dig(t, pod, "spec", "volumes").([]any) {
		v := volume.(map[string]any)
		if v["name"] == "websocket-tls" {
			require.Equal(t, "nats-websocket-tls", dig(t, v, "secret", "secretName"))
			certificateVolume = true
		}
	}
	require.True(t, certificateVolume, "websocket TLS Secret was not mounted")

	certDir, tlsConfig := websocketTLS(t)
	stalledLimits := loadedWebsocketLimits(t, websocketOptions(t, r.authConf, ws, certDir))

	controlArgs := websocketArgs(t, keys, staticKey, fallbackKey)
	require.NoError(t, json.Unmarshal([]byte(`{"websocket":null}`), controlArgs))
	controlSettings, err := gcp.ResolveClusteredNatsHub(controlArgs)
	require.NoError(t, err)
	controlWS := mapsCloneWebsocket(ws)
	delete(controlWS, "no_auth_user")
	control := websocketServer(t, controlSettings.AuthConf, controlWS, certDir, patientWebsocketOptions(t, stalledLimits, websocketNoLimit))
	controlStatic, err := testnats.ConnectSeed(t, control.WebsocketURL()+"/", staticSeed, natsgo.Secure(tlsConfig), natsgo.Timeout(testwait.UntilGiveUp(t)))
	require.NoError(t, err, "control: the unmodified static user must connect over WSS")
	controlStatic.Close()
	anonymous, err := natsgo.Connect(control.WebsocketURL()+"/", natsgo.Secure(tlsConfig), natsgo.NoReconnect(), natsgo.Timeout(testwait.UntilGiveUp(t)))
	require.NoError(t, err, "control: top-level session fallback must admit an anonymous websocket")
	anonymous.Close()
	control.Shutdown()
	control.WaitForShutdown()

	server := websocketServer(t, r.authConf, ws, certDir, patientWebsocketOptions(t, stalledLimits, websocketNoLimit))
	seedDir := t.TempDir()
	require.NoError(t, keys.WriteSeeds(seedDir))
	key, err := proof.NewKey()
	require.NoError(t, err)
	thumb, err := (&jose.JSONWebKey{Key: key.Public()}).Thumbprint(crypto.SHA256)
	require.NoError(t, err)
	const token = "example-session-token"
	var revoked atomic.Bool
	answer := oauthwire.Introspection{Active: true, Session: "ses_wss", Person: "person@example.com",
		ClientID: ciphertoken.ExchangeClientID, ProjectScope: ciphertoken.ProjectScopePerson,
		Thumbprint: base64.RawURLEncoding.EncodeToString(thumb), ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8))}
	deps := natscallout.Deps{Clock: clocktest.New(time.Now()), Introspect: func(_ context.Context, got string) (oauthwire.Introspection, error) {
		if got != token || revoked.Load() {
			return oauthwire.Introspection{}, nil
		}
		return answer, nil
	}}
	callout, err := natscallout.Start(t.Context(), natscallout.Settings{URLs: []string{server.ClientURL()}, SilentCutPingInterval: time.Duration(1<<63 - 1),
		SeedFile: filepath.Join(seedDir, "service.seed"), IssuerSeedFile: filepath.Join(seedDir, "issuer.seed"),
		XKeySeedFile: filepath.Join(seedDir, "xkey.seed")}, deps)
	require.NoError(t, err)
	t.Cleanup(callout.Close)
	require.NoError(t, callout.Ready(testwait.Context(t)))
	legacy, err := natsgo.Connect(server.ClientURL(), natsgo.NoReconnect(), natsgo.Timeout(testwait.UntilGiveUp(t)))
	require.NoError(t, err, "TCP's anonymous session fallback is unchanged")
	legacy.Close()

	sessionOptions := func() []natsgo.Option {
		return []natsgo.Option{
			natsgo.UserJWT(func() (string, error) { return "-", nil }, func(nonce []byte) ([]byte, error) {
				p, err := cipherclient.ConnectionProof(key, token, string(nonce))
				return []byte(p), err
			}),
			natsgo.Token(token), natsgo.NoReconnect(), natsgo.Timeout(testwait.UntilGiveUp(t)),
		}
	}
	wrongName := tlsConfig.Clone()
	wrongName.ServerName = "wrong.internal.example"
	_, err = natsgo.Connect(server.WebsocketURL()+"/", append(sessionOptions(), natsgo.Secure(wrongName))...)
	require.ErrorContains(t, err, "certificate", "TLS must reject a hostname outside the certificate")
	_, err = natsgo.Connect(strings.Replace(server.WebsocketURL(), "wss://", "ws://", 1)+"/", sessionOptions()...)
	require.Error(t, err, "the websocket must not accept cleartext")
	require.NotErrorIs(t, err, natsgo.ErrAuthorization, "the cleartext control must fail before authorization")

	_, err = natsgo.Connect(server.WebsocketURL()+"/", natsgo.Secure(tlsConfig), natsgo.NoReconnect(),
		natsgo.Timeout(testwait.UntilGiveUp(t)), natsgo.Name("anonymous-wss-probe"))
	requireAuthFailure(t, server, "anonymous-wss-probe", "websocket", err, "anonymous websocket CONNECT")

	for _, probe := range []struct{ seed, name string }{
		{staticSeed, "static-wss-probe"}, {keys.ServiceSeed, "service-wss-probe"},
	} {
		_, err := testnats.ConnectSeed(t, server.WebsocketURL()+"/", probe.seed, natsgo.Secure(tlsConfig),
			natsgo.Timeout(testwait.UntilGiveUp(t)), natsgo.Name(probe.name))
		requireAuthFailure(t, server, probe.name, "websocket", err, "a configured static key over WSS")
	}
	static, err := testnats.ConnectSeed(t, server.ClientURL(), staticSeed, natsgo.Timeout(testwait.UntilGiveUp(t)))
	require.NoError(t, err, "the same static key must still authenticate over TCP")
	t.Cleanup(static.Close)

	want, err := natsgrant.Session("ses_wss")
	require.NoError(t, err)
	for _, address := range []string{server.ClientURL(), server.WebsocketURL() + "/"} {
		t.Run(address, func(t *testing.T) {
			var nonce, signed string
			opts := []natsgo.Option{natsgo.UserJWT(func() (string, error) { return "-", nil }, func(challenge []byte) ([]byte, error) {
				nonce = string(challenge)
				var err error
				signed, err = cipherclient.ConnectionProof(key, token, nonce)
				return []byte(signed), err
			}), natsgo.Token(token), natsgo.NoReconnect(), natsgo.Timeout(testwait.UntilGiveUp(t))}
			if strings.HasPrefix(address, "wss://") {
				opts = append(opts, natsgo.Secure(tlsConfig))
			}
			errs := make(chan error, 8)
			ctx, cancel := clock.WithShownDeadline(testwait.Context(t))
			defer cancel()
			opts = append(opts, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { errs <- err }))
			conn, err := natsgo.Connect(address, opts...)
			require.NoError(t, err)
			t.Cleanup(conn.Close)
			decision, err := natscallout.Decide(t.Context(), deps, nil, natscallout.Request{Token: token, Nonce: nonce, Sig: base64.RawURLEncoding.EncodeToString([]byte(signed))})
			require.NoError(t, err)
			require.Equal(t, want, decision.Grant, "the live session credential's callout decision")
			cid, err := conn.GetClientID()
			require.NoError(t, err)
			require.Equal(t, "$G", server.GetClient(cid).Account().Name)
			connections, err := server.Connz(&natsserver.ConnzOptions{Username: true})
			require.NoError(t, err)
			found := false
			for _, entry := range connections.Conns {
				if entry.Cid == cid {
					require.Equal(t, "session/ses_wss", entry.AuthorizedUser)
					found = true
				}
			}
			require.True(t, found, "session connection not found")
			violation := func(subject string) {
				t.Helper()
				err := testwait.Receive(t, "the server's refusal of "+subject, errs)
				require.Contains(t, err.Error(), subject)
			}
			for _, subject := range []string{bus.DeliverSubject("ses_wss"), contracts.AgentStreamControlSubject("ses_wss")} {
				sub, err := conn.SubscribeSync(subject)
				require.NoError(t, err)
				require.NoError(t, conn.FlushWithContext(ctx))
				require.NoError(t, static.Publish(subject, []byte("own")))
				require.NoError(t, static.FlushWithContext(ctx))
				msg, err := sub.NextMsgWithContext(ctx)
				require.NoError(t, err)
				require.Equal(t, "own", string(msg.Data))
			}
			for _, subject := range []string{bus.DeliverSubject("ses_other"), contracts.AgentStreamControlSubject("ses_other")} {
				_, err := conn.SubscribeSync(subject)
				require.NoError(t, err)
				require.NoError(t, conn.FlushWithContext(ctx))
				violation(subject)
			}
			for _, subject := range []string{"_INBOX.example.ses_wss.reply", contracts.AgentStreamFramesSubject("ses_wss")} {
				sub, err := static.SubscribeSync(subject)
				require.NoError(t, err)
				require.NoError(t, static.FlushWithContext(ctx))
				require.NoError(t, conn.Publish(subject, []byte("own")))
				require.NoError(t, conn.FlushWithContext(ctx))
				msg, err := sub.NextMsgWithContext(ctx)
				require.NoError(t, err)
				require.Equal(t, "own", string(msg.Data))
				require.NoError(t, sub.Unsubscribe())
			}
			for _, subject := range []string{"_INBOX.example.ses_other.reply", contracts.AgentStreamFramesSubject("ses_other")} {
				require.NoError(t, conn.Publish(subject, nil))
				require.NoError(t, conn.FlushWithContext(ctx))
				violation(subject)
			}
		})
	}

	revoked.Store(true)
	for i, address := range []string{server.ClientURL(), server.WebsocketURL() + "/"} {
		name := fmt.Sprintf("revoked-probe-%d", i)
		opts := []natsgo.Option{natsgo.UserJWT(func() (string, error) { return "-", nil }, func(nonce []byte) ([]byte, error) {
			p, err := cipherclient.ConnectionProof(key, token, string(nonce))
			return []byte(p), err
		}), natsgo.Token(token), natsgo.NoReconnect(), natsgo.Timeout(testwait.UntilGiveUp(t)), natsgo.Name(name)}
		if strings.HasPrefix(address, "wss://") {
			opts = append(opts, natsgo.Secure(tlsConfig))
		}
		_, err := natsgo.Connect(address, opts...)
		requireAuthFailure(t, server, name, "", err, "the revoked credential on "+address)
	}

	args.SessionUser = nil
	without := renderClusteredHubArgs(t, liveHubKeys{}, args)
	withoutWS := websocketConfig(t, without)
	_, set := withoutWS["no_auth_user"]
	require.False(t, set)
	noFallback := websocketServer(t, without.authConf, withoutWS, certDir, patientWebsocketOptions(t, stalledLimits, websocketNoLimit))
	noFallbackCallout, err := natscallout.Start(t.Context(), natscallout.Settings{URLs: []string{noFallback.ClientURL()}, SilentCutPingInterval: time.Duration(1<<63 - 1),
		SeedFile: filepath.Join(seedDir, "service.seed"), IssuerSeedFile: filepath.Join(seedDir, "issuer.seed"),
		XKeySeedFile: filepath.Join(seedDir, "xkey.seed")}, deps)
	require.NoError(t, err)
	t.Cleanup(noFallbackCallout.Close)
	require.NoError(t, noFallbackCallout.Ready(testwait.Context(t)))
	revoked.Store(false)
	noFallbackSession, err := natsgo.Connect(noFallback.WebsocketURL()+"/", natsgo.Secure(tlsConfig),
		natsgo.UserJWT(func() (string, error) { return "-", nil }, func(nonce []byte) ([]byte, error) {
			p, err := cipherclient.ConnectionProof(key, token, string(nonce))
			return []byte(p), err
		}), natsgo.Token(token), natsgo.NoReconnect(), natsgo.Timeout(testwait.UntilGiveUp(t)))
	require.NoError(t, err, "control: this WSS server admits a callout-authorized session")
	noFallbackSession.Close()
	_, err = natsgo.Connect(noFallback.WebsocketURL()+"/", natsgo.Secure(tlsConfig), natsgo.NoReconnect(),
		natsgo.Timeout(testwait.UntilGiveUp(t)), natsgo.Name("anonymous-no-fallback-probe"))
	requireAuthFailure(t, noFallback, "anonymous-no-fallback-probe", "websocket", err, "anonymous WSS without a top-level fallback")
}

type websocketDialAttempt struct {
	address   string
	reconnect bool
}

type fixedNameDialer struct {
	ctx            context.Context
	address        string
	reconnectPhase *atomic.Bool
	attempts       *testwait.Stream[websocketDialAttempt]
	forcing        *reconnectForcing
}

func (d fixedNameDialer) Dial(network, address string) (net.Conn, error) {
	entry := d.forcing.dialEntry(address)
	d.attempts.Add(websocketDialAttempt{address: address, reconnect: d.reconnectPhase.Load()})
	if address != "nats.internal.example:443" {
		return nil, fmt.Errorf("unexpected WSS dial destination %q", address)
	}
	conn, err := (&net.Dialer{}).DialContext(d.ctx, network, d.address)
	if err != nil {
		return nil, err
	}
	d.forcing.dialed(entry, conn)
	context.AfterFunc(d.ctx, func() { _ = conn.Close() })
	return conn, nil
}

type websocketRefusalLog struct {
	serverErrors
}

func (l *websocketRefusalLog) Warnf(format string, v ...any) {
	l.Errorf(format, v...)
}

type websocketRefusalObservation struct {
	request   natscallout.Request
	reconnect bool
	injected  bool
	err       error
	ctxErr    error
}

func TestClusteredNatsHubWebsocketReconnectViaConfiguredName(t *testing.T) {
	t.Parallel()
	testClusteredNatsHubWebsocketReconnect(t, 0, 0, websocketNoLimit)
}

func TestClusteredNatsHubWebsocketTemporaryRefusal(t *testing.T) {
	t.Parallel()
	t.Run("initial", func(t *testing.T) {
		testClusteredNatsHubWebsocketReconnect(t, 1, 0, websocketNoLimit)
	})
	t.Run("reconnect", func(t *testing.T) {
		testClusteredNatsHubWebsocketReconnect(t, 0, 2, websocketNoLimit)
	})
}

func testClusteredNatsHubWebsocketReconnect(t *testing.T, initialRefusals, reconnectRefusals int, limit websocketFailoverLimit) {
	t.Helper()
	forcing := newReconnectForcing(t)
	keys := testnats.NewCalloutKeys(t)
	staticSeed, staticKey := testnats.User(t)
	_, fallbackKey := testnats.User(t)
	args := websocketArgs(t, keys, staticKey, fallbackKey)
	r := renderClusteredHubArgs(t, liveHubKeys{}, args)
	ws := websocketConfig(t, r)
	require.Equal(t, "nats.internal.example:443", ws["advertise"])
	values := chartValues(t, runClusteredHub(t, args))
	cluster := values["config"].(map[string]any)["cluster"].(map[string]any)
	noAdvertise := cluster["noAdvertise"].(bool)
	require.True(t, noAdvertise, "TCP discovery stays disabled")
	certDir, tlsConfig := websocketTLS(t)
	configureCluster := func(opts *natsserver.Options) {
		opts.Cluster.Name = "test-hub"
		opts.Cluster.Host = opts.Host
		opts.Cluster.Port = -1
		opts.Cluster.NoAdvertise = noAdvertise
	}
	stalledLimits := loadedWebsocketLimits(t, websocketOptions(t, r.authConf, ws, certDir))
	first := websocketServer(t, r.authConf, ws, certDir, configureCluster, patientWebsocketOptions(t, stalledLimits, websocketNoLimit))
	forcing.watch(first)
	route, err := url.Parse("nats://" + first.ClusterAddr().String())
	require.NoError(t, err)
	second := websocketServer(t, r.authConf, ws, certDir, configureCluster, patientWebsocketOptions(t, stalledLimits, limit), func(opts *natsserver.Options) {
		opts.Routes = []*url.URL{route}
	})
	forcing.watch(second)
	testwait.Until(t, "both NATS servers to form a route", func() ([2]int, bool) {
		routes := [2]int{first.NumRoutes(), second.NumRoutes()}
		return routes, routes[0] > 0 && routes[1] > 0
	})
	tcp, err := testnats.ConnectSeed(t, first.ClientURL(), staticSeed, natsgo.Timeout(testwait.UntilGiveUp(t)))
	require.NoError(t, err)
	require.Empty(t, tcp.DiscoveredServers(), "existing TCP clients must not discover pod addresses")
	tcp.Close()

	seedDir := t.TempDir()
	require.NoError(t, keys.WriteSeeds(seedDir))
	key, err := proof.NewKey()
	require.NoError(t, err)
	thumb, err := (&jose.JSONWebKey{Key: key.Public()}).Thumbprint(crypto.SHA256)
	require.NoError(t, err)
	const token = "reconnect-session-token"
	answer := oauthwire.Introspection{Active: true, Session: "ses_reconnect", Person: "person@example.com",
		ClientID: ciphertoken.ExchangeClientID, ProjectScope: ciphertoken.ProjectScopePerson,
		Thumbprint: base64.RawURLEncoding.EncodeToString(thumb), ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8))}
	temporary := initialRefusals+reconnectRefusals > 0
	reconnectPhase := &atomic.Bool{}
	fake := clocktest.New(time.Now())
	probe := newWebsocketFailoverProbe(t, limit, reconnectPhase, fake)
	var initialRemaining, reconnectRemaining atomic.Int64
	initialRemaining.Store(int64(initialRefusals))
	reconnectRemaining.Store(int64(reconnectRefusals))
	introspectionFailure := errors.New("test session introspection dependency unavailable")
	var refusals struct {
		sync.Mutex
		items []websocketRefusalObservation
	}
	deps := natscallout.Deps{Clock: fake, Metrics: natscallout.NewMetrics(probe.registry), Introspect: func(_ context.Context, got string) (oauthwire.Introspection, error) {
		if got != token {
			return oauthwire.Introspection{}, nil
		}
		return answer, nil
	}}
	decide := natscallout.DecideFunc(natscallout.Decide)
	if temporary {
		decide = func(ctx context.Context, deps natscallout.Deps, services []config.NATSService, req natscallout.Request) (natscallout.Decision, error) {
			phase := reconnectPhase.Load()
			injected := false
			dependency := deps.Introspect
			deps.Introspect = func(ctx context.Context, got string) (oauthwire.Introspection, error) {
				if got == token && req.Token == token {
					switch {
					case !phase && req.ServerID == first.ID():
						injected = initialRemaining.Add(-1) >= 0
					case phase && req.ServerID == second.ID():
						injected = reconnectRemaining.Add(-1) >= 0
					}
					if injected {
						return oauthwire.Introspection{}, introspectionFailure
					}
				}
				return dependency(ctx, got)
			}
			decision, err := natscallout.Decide(ctx, deps, services, req)
			ctxErr := ctx.Err()
			if injected || err != nil || ctxErr != nil {
				refusals.Lock()
				refusals.items = append(refusals.items, websocketRefusalObservation{request: req, reconnect: phase, injected: injected, err: err, ctxErr: ctxErr})
				refusals.Unlock()
			}
			return decision, err
		}
	}
	deps.Introspect = forcing.introspection(deps.Introspect)
	decide = probe.deciding(decide)
	callout, err := natscallout.StartDeciding(t.Context(), natscallout.Settings{URLs: []string{second.ClientURL()}, SilentCutPingInterval: time.Duration(1<<63 - 1),
		SeedFile: filepath.Join(seedDir, "service.seed"), IssuerSeedFile: filepath.Join(seedDir, "issuer.seed"),
		XKeySeedFile: filepath.Join(seedDir, "xkey.seed")}, deps, decide)
	require.NoError(t, err)
	t.Cleanup(callout.Close)
	t.Cleanup(forcing.release)
	t.Cleanup(probe.release)
	require.NoError(t, callout.Ready(testwait.Context(t)))
	testwait.Until(t, "the first hub's routed auth-service subscription", func() (bool, bool) {
		interested := first.GlobalAccount().SubscriptionInterest("$SYS.REQ.USER.AUTH")
		return interested, interested
	})
	firstRefusals, secondRefusals := &websocketRefusalLog{}, &websocketRefusalLog{}
	if temporary || limit != websocketNoLimit {
		first.SetLogger(firstRefusals, false, false)
		second.SetLogger(secondRefusals, false, false)
		if limit == websocketCalloutReplyLimit {
			second.SetLogger(&probe.log, true, false)
		} else if limit != websocketNoLimit {
			second.SetLogger(&probe.log, false, false)
		}
	}

	firstURL, err := url.Parse(first.WebsocketURL())
	require.NoError(t, err)
	secondURL, err := url.Parse(second.WebsocketURL())
	require.NoError(t, err)
	routeState := startWebsocketFailoverRoute(t, firstURL.Host, probe, forcing)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	dialer := fixedNameDialer{ctx: ctx, address: routeState.address, reconnectPhase: reconnectPhase, attempts: &testwait.Stream[websocketDialAttempt]{}, forcing: forcing}
	var retryErrors websocketRetryErrors
	recordRetryError := func(err error, attempt bool) {
		forcing.failure(fmt.Sprintf("reconnect-attempt=%v", attempt), err)
		retryErrors.Lock()
		if attempt {
			retryErrors.attempts = append(retryErrors.attempts, err)
		} else {
			retryErrors.asynchronous = append(retryErrors.asynchronous, err)
		}
		retryErrors.Unlock()
	}
	t.Cleanup(func() {
		if t.Failed() {
			retryErrors.Lock()
			attempts, asynchronous := retryErrors.attempts, retryErrors.asynchronous
			retryErrors.Unlock()
			t.Logf("WSS reconnect-attempt errors: %v; asynchronous errors: %v", attempts, asynchronous)
		}
	})
	reconnected := make(chan struct{})
	reconnect := sync.OnceFunc(func() { close(reconnected) })
	options := []natsgo.Option{natsgo.Secure(tlsConfig),
		natsgo.SetCustomDialer(dialer), natsgo.SkipHostLookup(), natsgo.IgnoreDiscoveredServers(),
		natsgo.Timeout(testwait.UntilGiveUp(t)),
		natsgo.UserJWT(func() (string, error) { return "-", nil }, func(nonce []byte) ([]byte, error) {
			probe.beforeProof(routeState)
			p, err := cipherclient.ConnectionProof(key, token, string(nonce))
			return []byte(p), err
		}), natsgo.Token(token), natsgo.ReconnectWait(50 * time.Millisecond), natsgo.MaxReconnects(-1),
		natsgo.ReconnectErrHandler(func(_ *natsgo.Conn, err error) { recordRetryError(err, true) }),
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { recordRetryError(err, false) }),
		natsgo.ReconnectHandler(func(*natsgo.Conn) { reconnect() }),
		natsgo.ClosedHandler(func(conn *natsgo.Conn) { probe.closed.Add(conn.LastError()) }),
	}
	if temporary {
		options = append(options, natsgo.IgnoreAuthErrorAbort(), natsgo.RetryOnFailedConnect(true))
	}
	if limit != websocketNoLimit {
		options = append(options, natsgo.Name(t.Name()))
	}
	conn, err := natsgo.Connect("wss://nats.internal.example:443/", options...)
	require.NoError(t, err)
	t.Cleanup(func() {
		probe.release()
		cancel()
		conn.Close()
	})
	testwait.Until(t, "the WSS client's initial connected state", func() (string, bool) {
		status := conn.Status()
		return fmt.Sprintf("status=%s, error=%v", status, conn.LastError()), status == natsgo.CONNECTED
	})
	require.Equal(t, first.ID(), conn.ConnectedServerId())
	require.Equal(t, "nats.internal.example:443", testwait.Next(t, "the initial WSS dial destination", dialer.attempts, func(websocketDialAttempt) bool { return true }).address)
	reconnectPhase.Store(true)
	forcing.arm()
	routeState.target.Store(secondURL.Host)
	first.Shutdown()
	first.WaitForShutdown()
	if limit != websocketNoLimit {
		probe.requireLimit(t, second, routeState, callout, conn, reconnected, &retryErrors, dialer.attempts, token)
		return
	}
	testwait.Receive(t, "the WSS client to reconnect after the first backend stopped", reconnected)
	require.Equal(t, second.ID(), conn.ConnectedServerId())
	require.Equal(t, "nats.internal.example:443", testwait.Next(t, "the WSS reconnect dial destination", dialer.attempts, func(attempt websocketDialAttempt) bool { return attempt.reconnect }).address)
	require.NoError(t, conn.FlushTimeout(testwait.UntilGiveUp(t)))
	if temporary {
		retryErrors.Lock()
		attempts, asynchronous := retryErrors.attempts, retryErrors.asynchronous
		retryErrors.Unlock()
		require.Len(t, attempts, initialRefusals+reconnectRefusals, "only the injected introspection outages may fail a temporary-refusal attempt")
		require.Len(t, asynchronous, reconnectRefusals, "only reconnect introspection outages produce asynchronous authorization errors")
		for _, err := range attempts {
			require.ErrorIs(t, err, natsgo.ErrAuthorization)
		}
		for _, err := range asynchronous {
			require.ErrorIs(t, err, natsgo.ErrAuthorization)
		}
		if reconnectRefusals == 2 {
			require.Equal(t, attempts[0].Error(), attempts[1].Error(), "the two reconnect refusals must produce identical client errors")
		}
		refusals.Lock()
		observations := refusals.items
		refusals.Unlock()
		require.Len(t, observations, initialRefusals+reconnectRefusals, "every unexpected request-scoped decision remains a failure")
		const introspectionRefusal = "broker unreachable: the token's introspection failed"
		serverRefusal := "Auth callout service returned an error: " + introspectionRefusal
		index := 0
		for _, phase := range []struct {
			log       *websocketRefusalLog
			serverID  string
			reconnect bool
			count     int
		}{{firstRefusals, first.ID(), false, initialRefusals}, {secondRefusals, second.ID(), true, reconnectRefusals}} {
			for range phase.count {
				observation := observations[index]
				index++
				require.Equal(t, phase.reconnect, observation.reconnect)
				require.Equal(t, phase.serverID, observation.request.ServerID)
				require.NotEmpty(t, observation.request.UserNkey)
				require.NotEmpty(t, observation.request.Nonce)
				require.Equal(t, token, observation.request.Token)
				require.True(t, observation.injected)
				require.NoError(t, observation.ctxErr, "an ended decision context is not the injected introspection outage")
				var refused *natscallout.Refusal
				require.ErrorAs(t, observation.err, &refused)
				require.Equal(t, "broker_unreachable", refused.Label)
				require.Equal(t, introspectionRefusal, refused.Reason)
				require.ErrorIs(t, refused.Cause, introspectionFailure)
				require.Equal(t, serverRefusal, testwait.Next(t, "the server's signed introspection outage refusal", &phase.log.Stream, func(line string) bool {
					return strings.HasPrefix(line, "Auth callout service returned an error:")
				}))
			}
		}
	}
}
