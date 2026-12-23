//go:build natslive

package gcp_test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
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
			out, err := net.DialTimeout("tcp", backend, 5*time.Second)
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
	t.Cleanup(func() { _ = listener.Close(); r.workers.Wait() })
	return r
}

func (r *rollRoute) set(index int, address string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.backends[index] = address
}

type rollNameDialer struct {
	address string
	bad     *atomic.Int64
}

func (d rollNameDialer) Dial(network, address string) (net.Conn, error) {
	if address != "nats.internal.example:443" {
		d.bad.Add(1)
		return nil, fmt.Errorf("unexpected WSS reconnect destination %q", address)
	}
	return net.DialTimeout(network, d.address, 5*time.Second)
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
	require.NoError(t, getJSON(server.MonitorURL()+"/varz", &result))
	require.NotEmpty(t, result.ID)
	require.Equal(t, "127.0.0.1", result.Websocket.Host)
	require.Positive(t, result.Websocket.Port)
	return net.JoinHostPort(result.Websocket.Host, strconv.Itoa(result.Websocket.Port)), result.ID
}

type rollSession struct {
	id         string
	key        *ecdsa.PrivateKey
	token      string
	conn       *natsgo.Conn
	reconnects atomic.Int64
	held       chan *natsgo.Msg
	holdNext   atomic.Bool

	mu          sync.Mutex
	downAt      time.Time
	longestDown time.Duration
}

func (s *rollSession) disconnected() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.downAt.IsZero() {
		s.downAt = time.Now()
	}
}

func (s *rollSession) reconnected() {
	s.reconnects.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.downAt.IsZero() {
		s.longestDown = max(s.longestDown, time.Since(s.downAt))
		s.downAt = time.Time{}
	}
}

type rollMeasurements struct {
	mu            sync.Mutex
	acked         map[uint64]string
	byClient      map[string]int
	received      map[string]map[uint64]int
	done          map[string]map[uint64]int
	times         map[string][]time.Time
	attempts      int
	failed        int
	replyFailures int
	dupeAcks      int
	bad           []string
}

func newRollMeasurements() *rollMeasurements {
	return &rollMeasurements{
		acked: make(map[uint64]string), byClient: make(map[string]int),
		received: make(map[string]map[uint64]int), done: make(map[string]map[uint64]int),
		times: make(map[string][]time.Time),
	}
}

func (m *rollMeasurements) problem(text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.bad = append(m.bad, text)
}

func (m *rollMeasurements) recordReceived(session string, seq uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.received[session] == nil {
		m.received[session] = make(map[uint64]int)
	}
	m.received[session][seq]++
}

func (m *rollMeasurements) recordReplyFailure() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.replyFailures++
}

func (m *rollMeasurements) recordDone(session string, seq uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.done[session] == nil {
		m.done[session] = make(map[uint64]int)
	}
	m.done[session][seq]++
	m.times[session] = append(m.times[session], time.Now())
}

func (m *rollMeasurements) recordPublish(session string, ack *natsgo.PubAck, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.attempts++
	if err != nil {
		m.failed++
		return
	}
	if ack == nil || ack.Stream != bus.Stream || ack.Sequence == 0 {
		m.bad = append(m.bad, fmt.Sprintf("invalid publish acknowledgement for %s: %+v", session, ack))
		return
	}
	if old, exists := m.acked[ack.Sequence]; exists {
		m.bad = append(m.bad, fmt.Sprintf("stream sequence %d acknowledged for %s and %s", ack.Sequence, old, session))
		return
	}
	m.acked[ack.Sequence] = session
	m.byClient[session]++
	if ack.Duplicate {
		m.dupeAcks++
	}
}

func (m *rollMeasurements) pending(session string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.byClient[session] - len(m.done[session])
}

func (m *rollMeasurements) clientCounts(sessions []*rollSession) map[string]int {
	m.mu.Lock()
	defer m.mu.Unlock()
	counts := make(map[string]int, len(sessions))
	for _, session := range sessions {
		counts[session.id] = m.byClient[session.id]
	}
	return counts
}

func (m *rollMeasurements) allAdvanced(before map[string]int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, count := range before {
		if m.byClient[id] <= count {
			return false
		}
	}
	return true
}

func (m *rollMeasurements) everySessionCompleted(sessions []*rollSession) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, session := range sessions {
		if len(m.done[session.id]) == 0 {
			return false
		}
	}
	return true
}

func (m *rollMeasurements) firstAfter(sessions []*rollSession, after time.Time) (map[string]time.Time, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	found := make(map[string]time.Time, len(sessions))
	for _, session := range sessions {
		for _, at := range m.times[session.id] {
			if !at.Before(after) {
				found[session.id] = at
				break
			}
		}
		if found[session.id].IsZero() {
			return found, false
		}
	}
	return found, true
}

func (m *rollMeasurements) allAcknowledgedDelivered() (int, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	missing := 0
	for seq, session := range m.acked {
		if m.done[session][seq] == 0 {
			missing++
		}
	}
	return missing, len(m.acked) > 0 && missing == 0
}

func (m *rollMeasurements) lastAcknowledged(session string) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	var latest uint64
	for seq, owner := range m.acked {
		if owner == session && seq > latest {
			latest = seq
		}
	}
	return latest
}

func rollEnvelope(session string, number int) (contracts.Envelope, []byte) {
	topic := contracts.LegacyAgentSubject(session)
	id := fmt.Sprintf("evt-roll-%s-%d", session, number)
	item := contracts.Envelope{EventID: id, Source: "agent", SourceEventID: id, Topic: topic,
		DedupeKey: "roll." + id, IssuedAt: contracts.NowMillis(), PayloadSummary: id, TraceID: "trace-" + id}
	data, err := json.Marshal(item)
	if err != nil {
		panic(err)
	}
	return item, data
}

func registerRollSession(t *testing.T, port int, session string, epoch int64) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"session_id": session, "self_subscribed": true, "topics": []string{},
		"delivery": map[string]any{"consumer": true, "epoch": fmt.Sprintf("epoch-%d", epoch)},
	})
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost,
		"http://127.0.0.1:"+strconv.Itoa(port)+"/v1/interests/subscribe", bytes.NewReader(body))
	require.NoError(t, err)
	req.Host = clusteredHubListenerLiveHost
	req.Header.Set("Content-Type", "application/json")
	response, err := liveListenerClient.Do(req)
	require.NoError(t, err)
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.StatusCode, "%s", answer)
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubWebsocketSequentialRollDurability(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	listenerSeed, listenerKey := testnats.User(t)
	_, fallbackKey := testnats.User(t)
	args := websocketArgs(t, keys, adminKey, fallbackKey)
	machineID := clusteredHubListenerLiveMachineID
	args.Users = append(args.Users, gcp.NATSUserArgs{Name: "roll-listener", NKey: listenerKey, ListenerMachineID: &machineID})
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
	listenerSeedFile := filepath.Join(seedDir, "listener.seed")
	adminSeedFile := filepath.Join(seedDir, "admin.seed")
	require.NoError(t, os.WriteFile(listenerSeedFile, []byte(listenerSeed), 0o600))
	require.NoError(t, os.WriteFile(adminSeedFile, []byte(adminSeed), 0o600))
	adminAuth, err := natsgo.NkeyOptionFromSeed(adminSeedFile)
	require.NoError(t, err)
	var publisherReconnects atomic.Int64
	admin, err := natsgo.Connect(cluster.URL(), adminAuth, natsgo.Name("roll-publisher"),
		natsgo.MaxReconnects(-1), natsgo.ReconnectWait(100*time.Millisecond),
		natsgo.ReconnectHandler(func(*natsgo.Conn) { publisherReconnects.Add(1) }))
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	require.NoError(t, bustest.Provision(admin, 3))
	js, err := admin.JetStream(natsgo.MaxWait(10 * time.Second))
	require.NoError(t, err)

	binary := buildLiveListener(t)
	listener, listenerPort := startReservedListener(t, "roll listener", binary, func(port int) []string {
		env, err := (core.ListenerConfig{
			MachineID: machineID, Port: port, ListenHost: "0.0.0.0",
			AllowedHosts: []string{clusteredHubListenerLiveHost},
			NATSReplicas: 3, StreamMaxBytes: 67108864,
		}).Env(cluster.URLs())
		require.NoError(t, err)
		return append(env, "ENVOY_API_ALLOW_UNAUTHENTICATED=1", "NATS_NKEY_SEED_FILE="+listenerSeedFile)
	})
	_, _, reads := awaitListenerStatus(t, listener, listenerPort, `"status":"healthy"`)
	require.NotZero(t, reads, "no /healthz answer was read while waiting for the roll listener")
	stream := testnats.AwaitStreamCopies(t, js, bus.Stream, 3)
	require.Equal(t, 3, stream.Config.Replicas)

	const count = 6
	var sessions []*rollSession
	answers := make(map[string]oauthwire.Introspection, count)
	for i := range count {
		key, err := proof.NewKey()
		require.NoError(t, err)
		thumbprint, err := (&jose.JSONWebKey{Key: key.Public()}).Thumbprint(crypto.SHA256)
		require.NoError(t, err)
		id := fmt.Sprintf("ses_roll_%d", i)
		token := "roll-token-" + id
		answer := oauthwire.Introspection{Active: true, Session: id, Person: "person@example.com",
			ClientID: ciphertoken.ExchangeClientID, ProjectScope: ciphertoken.ProjectScopePerson,
			Thumbprint: base64.RawURLEncoding.EncodeToString(thumbprint), ExpiresAt: time.Now().Add(time.Hour).Unix()}
		answers[token] = answer
		sessions = append(sessions, &rollSession{id: id, key: key, token: token, held: make(chan *natsgo.Msg, 1)})
	}
	deps := natscallout.Deps{Introspect: func(_ context.Context, token string) (oauthwire.Introspection, error) {
		return answers[token], nil
	}}
	for i, server := range cluster.Servers {
		service, err := natscallout.Start(t.Context(), natscallout.Settings{URLs: []string{server.URL()},
			SeedFile: filepath.Join(seedDir, "service.seed"), IssuerSeedFile: filepath.Join(seedDir, "issuer.seed"),
			XKeySeedFile: filepath.Join(seedDir, "xkey.seed")}, deps)
		require.NoError(t, err, "start auth service %d", i)
		t.Cleanup(service.Close)
		require.NoError(t, service.Ready(t.Context()), "auth service %d", i)
	}

	var backends [3]string
	for i, server := range cluster.Servers {
		backends[i], _ = rollWebsocketAddress(t, server)
	}
	route := startRollRoute(t, backends)
	var badDial atomic.Int64
	measurements := newRollMeasurements()
	for _, session := range sessions {
		session := session
		conn, err := natsgo.Connect("wss://nats.internal.example:443/", natsgo.Secure(tlsConfig),
			natsgo.SetCustomDialer(rollNameDialer{address: route.listener.Addr().String(), bad: &badDial}),
			natsgo.SkipHostLookup(), natsgo.IgnoreDiscoveredServers(), natsgo.Name("roll-"+session.id),
			natsgo.UserJWT(func() (string, error) { return "-", nil }, func(nonce []byte) ([]byte, error) {
				p, err := cipherclient.ConnectionProof(session.key, session.token, string(nonce))
				return []byte(p), err
			}), natsgo.Token(session.token), natsgo.MaxReconnects(-1), natsgo.ReconnectWait(100*time.Millisecond),
			natsgo.DisconnectErrHandler(func(*natsgo.Conn, error) { session.disconnected() }),
			natsgo.ReconnectHandler(func(*natsgo.Conn) { session.reconnected() }))
		require.NoError(t, err)
		session.conn = conn
		t.Cleanup(conn.Close)
		_, err = conn.Subscribe(bus.DeliverSubject(session.id), func(msg *natsgo.Msg) {
			if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
				_ = msg.Respond([]byte("done"))
				return
			}
			seq, err := strconv.ParseUint(msg.Header.Get("Envoy-Stream-Seq"), 10, 64)
			if err != nil || seq == 0 || msg.Reply == "" {
				measurements.problem(fmt.Sprintf("%s got a malformed relay frame: seq=%q reply=%q", session.id, msg.Header.Get("Envoy-Stream-Seq"), msg.Reply))
				return
			}
			var item contracts.Envelope
			if err := json.Unmarshal(msg.Data, &item); err != nil || item.Topic != contracts.LegacyAgentSubject(session.id) {
				measurements.problem(fmt.Sprintf("%s got a frame with an invalid envelope: %v, topic %q", session.id, err, item.Topic))
				return
			}
			measurements.recordReceived(session.id, seq)
			if session.holdNext.Load() {
				select {
				case session.held <- msg:
				default:
				}
				return
			}
			if err := msg.Respond([]byte("done")); err != nil {
				measurements.recordReplyFailure()
				return
			}
			if err := conn.FlushTimeout(5 * time.Second); err != nil {
				measurements.recordReplyFailure()
				return
			}
			measurements.recordDone(session.id, seq)
		})
		require.NoError(t, err)
		require.NoError(t, conn.FlushTimeout(10*time.Second))
	}
	if !t.Run("register sessions", func(t *testing.T) {
		for _, session := range sessions {
			t.Run(session.id, func(t *testing.T) {
				t.Parallel()
				registerRollSession(t, listenerPort, session.id, 1)
				name, ok := bus.SessionConsumerName(session.id)
				require.True(t, ok)
				testnats.AwaitConsumerCopies(t, js, bus.Stream, name, 3)
			})
		}
	}) {
		return
	}

	control := sessions[0]
	control.holdNext.Store(true)
	item, data := rollEnvelope(control.id, 0)
	ack, err := js.Publish(item.Topic, data, natsgo.MsgId(item.EventID))
	require.NoError(t, err)
	measurements.recordPublish(control.id, ack, nil)
	ctx := testwait.Context(t)
	var held *natsgo.Msg
	select {
	case held = <-control.held:
	case <-ctx.Done():
		t.Fatal("the control PubAck did not reach the WSS session")
	}
	name, ok := bus.SessionConsumerName(control.id)
	require.True(t, ok)
	testwait.Eventually(t, "the durable to hold the control message unacknowledged", func() bool {
		info, err := js.ConsumerInfo(bus.Stream, name, natsgo.Context(ctx))
		return err == nil && info.Delivered.Stream >= ack.Sequence && info.NumAckPending > 0 && info.AckFloor.Stream < ack.Sequence
	})
	control.holdNext.Store(false)
	require.NoError(t, held.Respond([]byte("done")))
	require.NoError(t, control.conn.FlushTimeout(10*time.Second))
	measurements.recordDone(control.id, ack.Sequence)
	testwait.Eventually(t, "the durable to acknowledge after done", func() bool {
		info, err := js.ConsumerInfo(bus.Stream, name, natsgo.Context(ctx))
		return err == nil && info.AckFloor.Stream >= ack.Sequence
	})

	publishCtx, stopPublishing := context.WithCancel(ctx)
	publisherStopped := make(chan struct{})
	go func() {
		const maxPendingPerSession = 8
		defer close(publisherStopped)
		ticks := time.NewTicker(20 * time.Millisecond)
		defer ticks.Stop()
		number := 1
		for publishCtx.Err() == nil {
			for _, session := range sessions {
				select {
				case <-publishCtx.Done():
					return
				case <-ticks.C:
				}
				if measurements.pending(session.id) >= maxPendingPerSession {
					continue
				}
				item, data := rollEnvelope(session.id, number)
				number++
				ctx, cancel := context.WithTimeout(publishCtx, 10*time.Second)
				ack, err := js.Publish(item.Topic, data, natsgo.MsgId(item.EventID), natsgo.Context(ctx))
				cancel()
				measurements.recordPublish(session.id, ack, err)
			}
		}
	}()
	t.Cleanup(func() { stopPublishing(); <-publisherStopped })
	initial := measurements.clientCounts(sessions)
	testwait.Eventually(t, "each session to have an acknowledged publish before the roll", func() bool {
		return measurements.allAdvanced(initial)
	})
	testwait.Eventually(t, "each session to finish a relay frame before the roll", func() bool {
		return measurements.everySessionCompleted(sessions)
	})
	var worstGap time.Duration
	var firstRestart time.Time
	for i, server := range cluster.Servers {
		_, stoppedID := rollWebsocketAddress(t, server)
		var victims []*rollSession
		for _, session := range sessions {
			if session.conn.ConnectedServerId() == stoppedID {
				victims = append(victims, session)
			}
		}
		require.NotEmpty(t, victims, "server %d had no WSS session before its stop", i)
		beforeReconnects := make(map[string]int64, len(victims))
		for _, session := range victims {
			beforeReconnects[session.id] = session.reconnects.Load()
		}
		route.set(i, "")
		server.Stop(t)
		if t.Failed() {
			return
		}
		testwait.Eventually(t, fmt.Sprintf("the sessions on member %d to reconnect", i), func() bool {
			for _, session := range victims {
				if session.reconnects.Load() <= beforeReconnects[session.id] || !session.conn.IsConnected() {
					return false
				}
			}
			return true
		})
		testnats.AwaitStreamLeader(t, js, bus.Stream, server.Name())
		for _, session := range sessions {
			item, data := rollEnvelope(session.id, -1-i)
			ack, err := js.Publish(item.Topic, data, natsgo.MsgId(item.EventID), natsgo.Context(ctx))
			require.NoError(t, err, "publish for %s while member %d is stopped", session.id, i)
			measurements.recordPublish(session.id, ack, nil)
		}
		restartedAt := time.Now()
		if firstRestart.IsZero() {
			firstRestart = restartedAt
		}
		server.Start(t)
		testnats.AwaitStreamCopies(t, js, bus.Stream, len(cluster.Servers))
		address, _ := rollWebsocketAddress(t, server)
		route.set(i, address)
		awaitListenerStatus(t, listener, listenerPort, `"status":"healthy"`)
		if !t.Run(fmt.Sprintf("resume after restarting member %d", i), func(t *testing.T) {
			for _, session := range victims {
				t.Run(session.id, func(t *testing.T) {
					t.Parallel()
					name, ok := bus.SessionConsumerName(session.id)
					require.True(t, ok)
					testnats.AwaitConsumerCopies(t, js, bus.Stream, name, len(cluster.Servers))
					require.NoError(t, session.conn.FlushWithContext(testwait.Context(t)))
					registerRollSession(t, listenerPort, session.id, 1+session.reconnects.Load())
				})
			}
		}) {
			return
		}
		var first map[string]time.Time
		testwait.Eventually(t, fmt.Sprintf("every session to finish a frame after member %d restarted", i), func() bool {
			var complete bool
			first, complete = measurements.firstAfter(sessions, restartedAt)
			return complete
		})
		for _, session := range sessions {
			gap := first[session.id].Sub(restartedAt)
			if gap > worstGap {
				worstGap = gap
			}
			t.Logf("member=%d session=%s first_done_after_restart=%s reconnects=%d", i, session.id, gap, session.reconnects.Load())
		}
	}
	stopPublishing()
	<-publisherStopped
	var missing int
	testwait.Eventually(t, "each acknowledged publish to complete its relay", func() bool {
		var complete bool
		missing, complete = measurements.allAcknowledgedDelivered()
		return complete
	})
	require.Zero(t, missing)
	for _, session := range sessions {
		floor := measurements.lastAcknowledged(session.id)
		require.Positive(t, floor)
		name, ok := bus.SessionConsumerName(session.id)
		require.True(t, ok)
		testwait.Eventually(t, fmt.Sprintf("session %s's durable to acknowledge through %d", session.id, floor), func() bool {
			info, err := js.ConsumerInfo(bus.Stream, name, natsgo.Context(ctx))
			return err == nil && info.AckFloor.Stream >= floor && info.NumAckPending == 0 && info.NumPending == 0
		})
	}

	measurements.mu.Lock()
	defer measurements.mu.Unlock()
	require.Empty(t, measurements.bad)
	require.Zero(t, measurements.dupeAcks, "each publish used a new message ID")
	require.Zero(t, badDial.Load(), "a client attempted a non-configured reconnect name")
	var maxReconnects int64
	var longestDown time.Duration
	for _, session := range sessions {
		maxReconnects = max(maxReconnects, session.reconnects.Load())
		session.mu.Lock()
		longestDown = max(longestDown, session.longestDown)
		session.mu.Unlock()
	}
	require.LessOrEqual(t, maxReconnects, int64(len(cluster.Servers)), "a client reconnected more often than the roll has members")
	distribution := make(map[int64]int)
	duplicates, ambiguous := 0, 0
	var longestPostRestartInterDoneGap time.Duration
	for _, session := range sessions {
		reconnects := session.reconnects.Load()
		distribution[reconnects]++
		t.Logf("session=%s pubacks=%d reconnects=%d", session.id, measurements.byClient[session.id], reconnects)
		for i := 1; i < len(measurements.times[session.id]); i++ {
			at := measurements.times[session.id][i]
			if !at.Before(firstRestart) {
				gap := at.Sub(measurements.times[session.id][i-1])
				if gap > longestPostRestartInterDoneGap {
					longestPostRestartInterDoneGap = gap
				}
			}
		}
		for seq, delivered := range measurements.received[session.id] {
			if _, acknowledged := measurements.acked[seq]; !acknowledged {
				ambiguous += delivered
			} else if delivered > 1 {
				duplicates += delivered - 1
			}
		}
	}
	t.Logf("attempts=%d pubacks=%d failed_or_unacknowledged=%d duplicates=%d ambiguous_arrivals=%d reply_failures=%d publisher_reconnects=%d WSS_reconnect_distribution=%v max_reconnects=%d servers=%d longest_disconnected=%s longest_restart_to_done=%s longest_post_restart_inter_done_gap=%s",
		measurements.attempts, len(measurements.acked), measurements.failed, duplicates, ambiguous,
		measurements.replyFailures, publisherReconnects.Load(), distribution, maxReconnects, len(cluster.Servers), longestDown, worstGap, longestPostRestartInterDoneGap)
}
