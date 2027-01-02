//go:build natslive

package gcp_test

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type rollRoute struct {
	listener net.Listener
	mu       sync.Mutex
	backends [3]string
	next     int
	workers  sync.WaitGroup
}

func startRollRoute(t *testing.T, backends [3]string) *rollRoute {
	t.Helper()
	listener, err := testport.ListenLoopback()
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	r := &rollRoute{listener: listener, backends: backends}
	r.workers.Add(1)
	go func() {
		defer r.workers.Done()
		for {
			in, err := listener.Accept()
			if err != nil {
				return
			}
			r.mu.Lock()
			backend := ""
			for range len(r.backends) {
				i := r.next % len(r.backends)
				r.next++
				if r.backends[i] != "" {
					backend = r.backends[i]
					break
				}
			}
			r.mu.Unlock()
			if backend == "" {
				_ = in.Close()
				continue
			}
			out, err := (&net.Dialer{}).DialContext(ctx, "tcp", backend)
			if err != nil {
				_ = in.Close()
				continue
			}
			r.workers.Add(2)
			go func() {
				defer r.workers.Done()
				_, _ = io.Copy(out, in)
				_ = out.Close()
				_ = in.Close()
			}()
			go func() {
				defer r.workers.Done()
				_, _ = io.Copy(in, out)
				_ = in.Close()
				_ = out.Close()
			}()
		}
	}()
	t.Cleanup(func() { cancel(); _ = listener.Close(); r.workers.Wait() })
	return r
}

func (r *rollRoute) set(index int, address string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.backends[index] = address
}

func rollWebsocketAddress(t *testing.T, server *testnats.Server) (string, string) {
	t.Helper()
	var result struct {
		ID        string `json:"server_id"`
		Websocket struct {
			Host string `json:"host"`
			Port int    `json:"port"`
		} `json:"websocket"`
	}
	requireJSON(t, server.MonitorURL()+"/varz", &result)
	require.NotEmpty(t, result.ID)
	require.Equal(t, "127.0.0.1", result.Websocket.Host)
	require.Positive(t, result.Websocket.Port)
	return net.JoinHostPort(result.Websocket.Host, strconv.Itoa(result.Websocket.Port)), result.ID
}

type rollSession struct {
	id, mailbox, live string
	key               *ecdsa.PrivateKey
	token             string
	conn              *natsgo.Conn
	reconnects        atomic.Int64
	heard             chan *natsgo.Msg
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubWebsocketSequentialRollDurability(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	_, fallbackKey := testnats.User(t)
	args := websocketArgs(t, keys, adminKey, fallbackKey)
	render := renderClusteredHubArgs(t, liveHubKeys{}, args)
	ws := websocketConfig(t, render)
	require.Equal(t, "nats.internal.example:443", ws["advertise"])
	certDir, tlsConfig := websocketTLS(t)
	ws["host"] = "127.0.0.1"
	ws["port"] = -1
	tlsFields := ws["tls"].(map[string]any)
	tlsFields["cert_file"] = filepath.Join(certDir, "tls.crt")
	tlsFields["key_file"] = filepath.Join(certDir, "tls.key")
	wsJSON, err := json.Marshal(ws)
	require.NoError(t, err)
	cluster := testnats.StartClusterConfigWithSeed(t, 3, render.authConf+"\nwebsocket: "+string(wsJSON)+"\n", adminSeed)

	seedDir := t.TempDir()
	require.NoError(t, keys.WriteSeeds(seedDir))
	admin := connectHub(t, cluster.URLs(), adminSeed, natsgo.Name("roll-publisher"), natsgo.Timeout(testwait.UntilGiveUp(t)),
		natsgo.SetCustomDialer(giveUpDialer{testwait.Context(t)}))
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	stores := topology.Declared()
	mailboxes := stores[slices.IndexFunc(stores, func(s topology.Store) bool { return s.Name() == native.MailboxStream })].Config()
	require.Equal(t, len(cluster.Servers), mailboxes.Replicas)
	mailboxes.MaxBytes = 64 << 20
	testnats.CreateStreamOn(t, admin, mailboxes)
	testnats.AwaitStreamCopies(t, js, native.MailboxStream, len(cluster.Servers))

	const count = 6
	rights := native.TokenAnswer{Scope: native.RoleScopePerson, OnBehalfOf: "person:person@example.com"}
	authority, err := native.EncodeTokenAnswer(rights)
	require.NoError(t, err)
	var sessions []*rollSession
	answers := make(map[string]oauthwire.Introspection, count)
	for i := range count {
		id := fmt.Sprintf("ses_roll_%d", i)
		session := &rollSession{id: id, token: "roll-token-" + id, heard: make(chan *natsgo.Msg, 8)}
		session.key, err = proof.NewKey()
		require.NoError(t, err)
		thumbprint, err := (&jose.JSONWebKey{Key: session.key.Public()}).Thumbprint(crypto.SHA256)
		require.NoError(t, err)
		contextID, err := rights.ContextID(id)
		require.NoError(t, err)
		session.mailbox, err = native.SessionMailboxSubject(id, contextID)
		require.NoError(t, err)
		session.live, err = native.SessionLiveSubject(id, contextID)
		require.NoError(t, err)
		answers[session.token] = oauthwire.Introspection{Active: true, Session: id, Person: "person@example.com",
			ClientID: ciphertoken.ExchangeClientID, ProjectScope: ciphertoken.ProjectScopePerson, Authority: authority,
			Thumbprint: base64.RawURLEncoding.EncodeToString(thumbprint), ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8))}
		sessions = append(sessions, session)
	}
	deps := natscallout.Deps{Introspect: func(_ context.Context, token string) (oauthwire.Introspection, error) {
		return answers[token], nil
	}}
	for i, server := range cluster.Servers {
		service, err := natscallout.Start(t.Context(), natscallout.Settings{URLs: []string{server.URL()},
			SeedFile: filepath.Join(seedDir, "service.seed"), IssuerSeedFile: filepath.Join(seedDir, "issuer.seed"),
			Protected:    websocketProtectedConsumers(t, args),
			XKeySeedFile: filepath.Join(seedDir, "xkey.seed")}, deps)
		require.NoError(t, err, "start auth service %d", i)
		t.Cleanup(service.Close)
		require.NoError(t, service.Ready(testwait.Context(t)), "auth service %d", i)
	}

	var backends [3]string
	for i, server := range cluster.Servers {
		backends[i], _ = rollWebsocketAddress(t, server)
	}
	route := startRollRoute(t, backends)
	var otherNames atomic.Int64
	ctx := testnats.Context(t)
	for _, session := range sessions {
		session.conn, err = natsgo.Connect("wss://nats.internal.example:443/", natsgo.Secure(tlsConfig),
			natsgo.SetCustomDialer(fixedNameDialer{ctx: ctx, address: route.listener.Addr().String(), otherNames: &otherNames}),
			natsgo.SkipHostLookup(), natsgo.IgnoreDiscoveredServers(), natsgo.Name("roll-"+session.id),
			natsgo.UserJWT(func() (string, error) { return "-", nil }, func(nonce []byte) ([]byte, error) {
				p, err := cipherclient.ConnectionProof(session.key, session.token, string(nonce))
				return []byte(p), err
			}), natsgo.Token(session.token), natsgo.MaxReconnects(-1), natsgo.ReconnectWait(100*time.Millisecond), natsgo.Timeout(testwait.UntilGiveUp(t)),
			natsgo.IgnoreAuthErrorAbort(), natsgo.ReconnectHandler(func(*natsgo.Conn) { session.reconnects.Add(1) }))
		require.NoError(t, err)
		t.Cleanup(session.conn.Close)
		_, err = session.conn.ChanSubscribe(session.live, session.heard)
		require.NoError(t, err)
		require.NoError(t, session.conn.FlushWithContext(ctx), "the flush of WSS session %s's subscription", session.id)
		require.NoError(t, session.conn.LastError(), "the hub's answer to WSS session %s's subscription", session.id)
	}

	stored := 0
	deliver := func(phase string) {
		t.Helper()
		for _, session := range sessions {
			cluster.AwaitInterest(t, session.live)
			stored++
			mail := fmt.Sprintf("mail %d", stored)
			_, err := js.Publish(session.mailbox, []byte(mail), natsgo.Context(ctx))
			require.NoError(t, err, "store the mail of %s %s", session.id, phase)
			msg := testwait.Receive(t, fmt.Sprintf("the mail of WSS session %s %s", session.id, phase), session.heard)
			require.Equal(t, mail, string(msg.Data), "what WSS session %s heard %s", session.id, phase)
		}
	}
	deliver("before the roll")
	for i, server := range cluster.Servers {
		_, stoppedID := rollWebsocketAddress(t, server)
		before := make(map[*rollSession]int64)
		for _, session := range sessions {
			if session.conn.ConnectedServerId() == stoppedID {
				before[session] = session.reconnects.Load()
			}
		}
		require.NotEmpty(t, before, "server %d had no WSS session before its stop", i)
		route.set(i, "")
		server.Stop(t)
		if t.Failed() {
			return
		}
		testwait.Until(t, fmt.Sprintf("the sessions on member %d to reconnect", i), func() (string, bool) {
			for session, reconnects := range before {
				if session.reconnects.Load() <= reconnects || !session.conn.IsConnected() {
					return fmt.Sprintf("%s is %s", session.id, session.conn.Status()), false
				}
			}
			return "", true
		})
		testnats.AwaitStreamLeader(t, js, native.MailboxStream, server.Name())
		deliver(fmt.Sprintf("while member %d is stopped", i))
		server.Start(t)
		testnats.AwaitStreamCopies(t, js, native.MailboxStream, len(cluster.Servers))
		address, _ := rollWebsocketAddress(t, server)
		route.set(i, address)
		deliver(fmt.Sprintf("after restarting member %d", i))
	}

	held := testnats.AwaitStreamCopies(t, js, native.MailboxStream, len(cluster.Servers))
	require.EqualValues(t, stored, held.State.Msgs, "the hub holds each piece of mail that it confirmed")
	require.Zero(t, otherNames.Load(), "a client dialed another name than the one it was given")
	for _, session := range sessions {
		require.LessOrEqual(t, session.reconnects.Load(), int64(len(cluster.Servers)), "WSS session %s reconnected more often than the roll has members", session.id)
	}
}
