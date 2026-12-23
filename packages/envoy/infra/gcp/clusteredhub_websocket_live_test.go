//go:build natslive

package gcp_test

import (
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

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/natsgrant"
)

// websocketConfig reads the websocket block Helm rendered, not a test copy of the chart values.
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

// websocketServer starts the rendered auth.conf and websocket block on isolated local ports.
// The only edits are the certificate paths, listener address and the test's choice of port.
func websocketServer(t *testing.T, auth string, ws map[string]any, certDir string, configure ...func(*natsserver.Options)) *natsserver.Server {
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
	for _, configureOptions := range configure {
		configureOptions(opts)
	}
	server, err := natsserver.NewServer(opts)
	require.NoError(t, err)
	go server.Start()
	t.Cleanup(func() { server.Shutdown(); server.WaitForShutdown() })
	require.True(t, server.ReadyForConnections(10*time.Second), "NATS did not start")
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

// requireAuthFailure requires that the attempt named name failed and that server recorded it as an
// authentication failure, of connection type kind unless kind is "". A refused client can meet the
// server's close while writing and report that instead of the -ERR, so the server's record decides.
func requireAuthFailure(t *testing.T, server *natsserver.Server, name, kind string, err error, what string) {
	t.Helper()
	require.Error(t, err, what)
	require.Eventually(t, func() bool {
		closed, err := server.Connz(&natsserver.ConnzOptions{State: natsserver.ConnClosed})
		if err != nil {
			return false
		}
		for _, entry := range closed.Conns {
			if entry.Name == name && (kind == "" || entry.Type == kind) && entry.Reason == "Authentication Failure" {
				return true
			}
		}
		return false
	}, 5*time.Second, 20*time.Millisecond, "the server recorded no authentication failure for %s", what)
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

	address, err := url.Parse(server.WebsocketURL())
	require.NoError(t, err)
	conn, err := net.DialTimeout("tcp", address.Host, time.Second)
	require.NoError(t, err)
	defer conn.Close()
	start := time.Now()
	require.NoError(t, conn.SetReadDeadline(start.Add(4*time.Second)))
	_, err = conn.Read(make([]byte, 1))
	elapsed := time.Since(start)
	t.Logf("idle TLS handshake ended after %s: %v", elapsed, err)
	require.Error(t, err)
	if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		t.Fatalf("server left an incomplete TLS handshake open for %s", elapsed)
	}
	require.Less(t, elapsed, 4*time.Second)
}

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

	// Control: the old authorization plus an unoverridden websocket admits the anonymous
	// session. A refusal below cannot pass merely because the fixture never served it.
	controlArgs := websocketArgs(t, keys, staticKey, fallbackKey)
	require.NoError(t, json.Unmarshal([]byte(`{"websocket":null}`), controlArgs))
	controlSettings, err := gcp.ResolveClusteredNatsHub(controlArgs)
	require.NoError(t, err)
	controlWS := mapsCloneWebsocket(ws)
	delete(controlWS, "no_auth_user")
	control := websocketServer(t, controlSettings.AuthConf, controlWS, certDir)
	controlStatic, err := testnats.ConnectSeed(t, control.WebsocketURL()+"/", staticSeed, natsgo.Secure(tlsConfig), natsgo.NoReconnect())
	require.NoError(t, err, "control: the unmodified static user must connect over WSS")
	controlStatic.Close()
	anonymous, err := natsgo.Connect(control.WebsocketURL()+"/", natsgo.Secure(tlsConfig), natsgo.NoReconnect())
	require.NoError(t, err, "control: top-level session fallback must admit an anonymous websocket")
	anonymous.Close()
	control.Shutdown()
	control.WaitForShutdown()

	server := websocketServer(t, r.authConf, ws, certDir)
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
		Thumbprint: base64.RawURLEncoding.EncodeToString(thumb), ExpiresAt: time.Now().Add(time.Hour).Unix()}
	deps := natscallout.Deps{Introspect: func(_ context.Context, got string) (oauthwire.Introspection, error) {
		if got != token || revoked.Load() {
			return oauthwire.Introspection{}, nil
		}
		return answer, nil
	}}
	callout, err := natscallout.Start(t.Context(), natscallout.Settings{URLs: []string{server.ClientURL()},
		SeedFile: filepath.Join(seedDir, "service.seed"), IssuerSeedFile: filepath.Join(seedDir, "issuer.seed"),
		XKeySeedFile: filepath.Join(seedDir, "xkey.seed")}, deps)
	require.NoError(t, err)
	t.Cleanup(callout.Close)
	require.NoError(t, callout.Ready(t.Context()))
	legacy, err := natsgo.Connect(server.ClientURL(), natsgo.NoReconnect())
	require.NoError(t, err, "TCP's anonymous session fallback is unchanged")
	legacy.Close()

	sessionOptions := func() []natsgo.Option {
		return []natsgo.Option{
			natsgo.UserJWT(func() (string, error) { return "-", nil }, func(nonce []byte) ([]byte, error) {
				p, err := cipherclient.ConnectionProof(key, token, string(nonce))
				return []byte(p), err
			}),
			natsgo.Token(token), natsgo.NoReconnect(), natsgo.Timeout(5 * time.Second),
		}
	}
	wrongName := tlsConfig.Clone()
	wrongName.ServerName = "wrong.internal.example"
	_, err = natsgo.Connect(server.WebsocketURL()+"/", append(sessionOptions(), natsgo.Secure(wrongName))...)
	require.ErrorContains(t, err, "certificate", "TLS must reject a hostname outside the certificate")
	_, err = natsgo.Connect(strings.Replace(server.WebsocketURL(), "wss://", "ws://", 1)+"/", sessionOptions()...)
	require.Error(t, err, "the websocket must not accept cleartext")
	require.NotErrorIs(t, err, natsgo.ErrAuthorization, "the cleartext control must fail before authorization")

	// Empty credentials are refused at CONNECT, not merely prevented from publishing.
	_, err = natsgo.Connect(server.WebsocketURL()+"/", natsgo.Secure(tlsConfig), natsgo.NoReconnect(), natsgo.Name("anonymous-wss-probe"))
	requireAuthFailure(t, server, "anonymous-wss-probe", "websocket", err, "anonymous websocket CONNECT")

	for _, probe := range []struct{ seed, name string }{
		{staticSeed, "static-wss-probe"}, {keys.ServiceSeed, "service-wss-probe"},
	} {
		_, err := testnats.ConnectSeed(t, server.WebsocketURL()+"/", probe.seed, natsgo.Secure(tlsConfig), natsgo.NoReconnect(), natsgo.Name(probe.name))
		requireAuthFailure(t, server, probe.name, "websocket", err, "a configured static key over WSS")
	}
	static, err := testnats.ConnectSeed(t, server.ClientURL(), staticSeed, natsgo.NoReconnect())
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
			}), natsgo.Token(token), natsgo.NoReconnect(), natsgo.Timeout(5 * time.Second)}
			if strings.HasPrefix(address, "wss://") {
				opts = append(opts, natsgo.Secure(tlsConfig))
			}
			errs := make(chan error, 8)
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
				select {
				case err := <-errs:
					require.Contains(t, err.Error(), subject)
				case <-time.After(5 * time.Second):
					t.Fatalf("the server did not refuse %s", subject)
				}
			}
			for _, subject := range []string{bus.DeliverSubject("ses_wss"), contracts.AgentStreamControlSubject("ses_wss")} {
				sub, err := conn.SubscribeSync(subject)
				require.NoError(t, err)
				require.NoError(t, conn.Flush())
				require.NoError(t, static.Publish(subject, []byte("own")))
				require.NoError(t, static.Flush())
				msg, err := sub.NextMsg(5 * time.Second)
				require.NoError(t, err)
				require.Equal(t, "own", string(msg.Data))
			}
			for _, subject := range []string{bus.DeliverSubject("ses_other"), contracts.AgentStreamControlSubject("ses_other")} {
				_, err := conn.SubscribeSync(subject)
				require.NoError(t, err)
				require.NoError(t, conn.Flush())
				violation(subject)
			}
			for _, subject := range []string{"_INBOX.example.ses_wss.reply", contracts.AgentStreamFramesSubject("ses_wss")} {
				sub, err := static.SubscribeSync(subject)
				require.NoError(t, err)
				require.NoError(t, static.Flush())
				require.NoError(t, conn.Publish(subject, []byte("own")))
				require.NoError(t, conn.Flush())
				msg, err := sub.NextMsg(5 * time.Second)
				require.NoError(t, err)
				require.Equal(t, "own", string(msg.Data))
				require.NoError(t, sub.Unsubscribe())
			}
			for _, subject := range []string{"_INBOX.example.ses_other.reply", contracts.AgentStreamFramesSubject("ses_other")} {
				require.NoError(t, conn.Publish(subject, nil))
				require.NoError(t, conn.Flush())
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
		}), natsgo.Token(token), natsgo.NoReconnect(), natsgo.Timeout(5 * time.Second), natsgo.Name(name)}
		if strings.HasPrefix(address, "wss://") {
			opts = append(opts, natsgo.Secure(tlsConfig))
		}
		_, err := natsgo.Connect(address, opts...)
		requireAuthFailure(t, server, name, "", err, "the revoked credential on "+address)
	}

	// A hub without the top-level fallback also refuses anonymous WSS, without inventing a user.
	args.SessionUser = nil
	without := renderClusteredHubArgs(t, liveHubKeys{}, args)
	withoutWS := websocketConfig(t, without)
	_, set := withoutWS["no_auth_user"]
	require.False(t, set)
	noFallback := websocketServer(t, without.authConf, withoutWS, certDir)
	noFallbackCallout, err := natscallout.Start(t.Context(), natscallout.Settings{URLs: []string{noFallback.ClientURL()},
		SeedFile: filepath.Join(seedDir, "service.seed"), IssuerSeedFile: filepath.Join(seedDir, "issuer.seed"),
		XKeySeedFile: filepath.Join(seedDir, "xkey.seed")}, deps)
	require.NoError(t, err)
	t.Cleanup(noFallbackCallout.Close)
	require.NoError(t, noFallbackCallout.Ready(t.Context()))
	revoked.Store(false)
	noFallbackSession, err := natsgo.Connect(noFallback.WebsocketURL()+"/", natsgo.Secure(tlsConfig),
		natsgo.UserJWT(func() (string, error) { return "-", nil }, func(nonce []byte) ([]byte, error) {
			p, err := cipherclient.ConnectionProof(key, token, string(nonce))
			return []byte(p), err
		}), natsgo.Token(token), natsgo.NoReconnect())
	require.NoError(t, err, "control: this WSS server admits a callout-authorized session")
	noFallbackSession.Close()
	_, err = natsgo.Connect(noFallback.WebsocketURL()+"/", natsgo.Secure(tlsConfig), natsgo.NoReconnect(), natsgo.Timeout(5*time.Second), natsgo.Name("anonymous-no-fallback-probe"))
	requireAuthFailure(t, noFallback, "anonymous-no-fallback-probe", "websocket", err, "anonymous WSS without a top-level fallback")
}

// fixedNameDialer maps the private name to the test's TCP load balancer while retaining the
// original host in the TLS handshake and recording every address the NATS client tried.
type fixedNameDialer struct {
	address  string
	attempts chan string
}

func (d fixedNameDialer) Dial(network, address string) (net.Conn, error) {
	d.attempts <- address
	if address != "nats.internal.example:443" {
		return nil, fmt.Errorf("unexpected WSS dial destination %q", address)
	}
	return net.DialTimeout(network, d.address, 5*time.Second)
}

func websocketTCPRoute(t *testing.T, initial string) (string, *atomic.Value) {
	t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(testport.LoopbackIP().String(), "0"))
	require.NoError(t, err)
	target := &atomic.Value{}
	target.Store(initial)
	var workers sync.WaitGroup
	workers.Add(1)
	go func() {
		defer workers.Done()
		for {
			in, err := listener.Accept()
			if err != nil {
				return
			}
			out, err := net.DialTimeout("tcp", target.Load().(string), 5*time.Second)
			if err != nil {
				in.Close()
				continue
			}
			workers.Add(2)
			go func() {
				defer workers.Done()
				io.Copy(out, in)
				out.Close()
				in.Close()
			}()
			go func() {
				defer workers.Done()
				io.Copy(in, out)
				in.Close()
				out.Close()
			}()
		}
	}()
	t.Cleanup(func() { listener.Close(); workers.Wait() })
	return listener.Addr().String(), target
}

func TestClusteredNatsHubWebsocketReconnectViaConfiguredName(t *testing.T) {
	t.Parallel()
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
	first := websocketServer(t, r.authConf, ws, certDir, configureCluster)
	route, err := url.Parse("nats://" + first.ClusterAddr().String())
	require.NoError(t, err)
	second := websocketServer(t, r.authConf, ws, certDir, configureCluster, func(opts *natsserver.Options) {
		opts.Routes = []*url.URL{route}
	})
	require.Eventually(t, func() bool { return first.NumRoutes() > 0 && second.NumRoutes() > 0 },
		10*time.Second, 20*time.Millisecond, "the two servers did not form a route")
	tcp, err := testnats.ConnectSeed(t, first.ClientURL(), staticSeed, natsgo.NoReconnect())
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
		Thumbprint: base64.RawURLEncoding.EncodeToString(thumb), ExpiresAt: time.Now().Add(time.Hour).Unix()}
	deps := natscallout.Deps{Introspect: func(_ context.Context, got string) (oauthwire.Introspection, error) {
		if got != token {
			return oauthwire.Introspection{}, nil
		}
		return answer, nil
	}}
	callout, err := natscallout.Start(t.Context(), natscallout.Settings{URLs: []string{second.ClientURL()},
		SeedFile: filepath.Join(seedDir, "service.seed"), IssuerSeedFile: filepath.Join(seedDir, "issuer.seed"),
		XKeySeedFile: filepath.Join(seedDir, "xkey.seed")}, deps)
	require.NoError(t, err)
	t.Cleanup(callout.Close)
	require.NoError(t, callout.Ready(t.Context()))
	// The callout subscribes on second, and first learns of that subscription only over the route.
	// A WSS client of first starts in the global account, where first publishes its authorization
	// request; before the interest arrives, first drops the request and waits out its 2s auth
	// timeout, and the client's 2s connect timeout ends Connect first, as an i/o timeout.
	require.Eventually(t, func() bool { return first.GlobalAccount().SubscriptionInterest(natsserver.AuthCalloutSubject) },
		10*time.Second, 20*time.Millisecond, "the callout's subscription on the second server did not reach the first over the route")

	firstURL, err := url.Parse(first.WebsocketURL())
	require.NoError(t, err)
	secondURL, err := url.Parse(second.WebsocketURL())
	require.NoError(t, err)
	address, target := websocketTCPRoute(t, firstURL.Host)
	dialer := fixedNameDialer{address: address, attempts: make(chan string, 16)}
	reconnected := make(chan struct{}, 1)
	conn, err := natsgo.Connect("wss://nats.internal.example:443/", natsgo.Secure(tlsConfig),
		natsgo.SetCustomDialer(dialer), natsgo.SkipHostLookup(), natsgo.IgnoreDiscoveredServers(),
		natsgo.UserJWT(func() (string, error) { return "-", nil }, func(nonce []byte) ([]byte, error) {
			p, err := cipherclient.ConnectionProof(key, token, string(nonce))
			return []byte(p), err
		}), natsgo.Token(token), natsgo.ReconnectWait(50*time.Millisecond), natsgo.MaxReconnects(100),
		natsgo.ReconnectHandler(func(*natsgo.Conn) { reconnected <- struct{}{} }))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	require.Equal(t, first.ID(), conn.ConnectedServerId())
	require.Equal(t, "nats.internal.example:443", <-dialer.attempts)
	target.Store(secondURL.Host)
	first.Shutdown()
	first.WaitForShutdown()
	select {
	case <-reconnected:
	case <-time.After(10 * time.Second):
		t.Fatal("the WSS client did not reconnect after the first backend stopped")
	}
	require.Equal(t, second.ID(), conn.ConnectedServerId())
	require.Equal(t, "nats.internal.example:443", <-dialer.attempts)
	require.NoError(t, conn.Flush())
}
