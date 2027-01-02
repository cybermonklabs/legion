//go:build natslive

package gcp_test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/nats"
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
	id         string
	key        *ecdsa.PrivateKey
	token      string
	conn       *natsgo.Conn
	reconnects atomic.Int64
	held       chan *natsgo.Msg
	holdNext   atomic.Bool
	refresh    chan struct{}
	registerMu sync.Mutex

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
	select {
	case s.refresh <- struct{}{}:
	default:
	}
}

func (s *rollSession) runRegistration(t *testing.T, port int, streamID string, measurements *rollMeasurements) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	go func() {
		defer close(done)
		ticks := time.NewTicker(contracts.SessionHeartbeat)
		defer ticks.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticks.C:
			case <-s.refresh:
			}
			if err := registerRollSession(ctx, port, s, measurements, streamID); err != nil && ctx.Err() == nil {
				t.Logf("refresh registration for %s: %v", s.id, err)
			}
		}
	}()
}

type rollMeasurements struct {
	mu            sync.Mutex
	acked         map[uint64]string
	byClient      map[string]int
	received      map[string]map[uint64]int
	done          map[string]map[uint64]int
	times         map[string][]time.Time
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

type rollResume struct {
	StreamID string `json:"stream_id"`
	Seq      uint64 `json:"seq"`
}

func (m *rollMeasurements) resume(session, streamID string) *rollResume {
	m.mu.Lock()
	defer m.mu.Unlock()
	var seq uint64
	for done := range m.done[session] {
		seq = max(seq, done)
	}
	for received := range m.received[session] {
		if m.done[session][received] == 0 {
			seq = min(seq, received-1)
		}
	}
	return &rollResume{StreamID: streamID, Seq: seq}
}

func (m *rollMeasurements) recordPublish(session string, ack *natsgo.PubAck) {
	m.mu.Lock()
	defer m.mu.Unlock()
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

var rollRegistrationClient = &http.Client{Transport: liveListenerClient.Transport}

func registerRollSession(ctx context.Context, port int, session *rollSession, measurements *rollMeasurements, streamID string) error {
	session.registerMu.Lock()
	defer session.registerMu.Unlock()
	delivery := map[string]any{"consumer": true, "epoch": fmt.Sprintf("epoch-%d", 1+session.reconnects.Load())}
	if measurements != nil {
		delivery["resume"] = measurements.resume(session.id, streamID)
	}
	body, err := json.Marshal(map[string]any{
		"session_id": session.id, "self_subscribed": true, "topics": []string{},
		"delivery": delivery,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"http://127.0.0.1:"+strconv.Itoa(port)+"/v1/interests/subscribe", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Host = clusteredHubListenerLiveHost
	req.Header.Set("Content-Type", "application/json")
	response, err := rollRegistrationClient.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK {
		return &rollRefusal{status: response.StatusCode, retryAfter: response.Header.Get("Retry-After"), answer: answer}
	}
	return nil
}

type rollRefusal struct {
	status     int
	retryAfter string
	answer     []byte
}

func (r *rollRefusal) Error() string {
	return fmt.Sprintf("register: status %d: %s", r.status, r.answer)
}

func (r *rollRefusal) wait() (time.Duration, bool) {
	if r.status != http.StatusServiceUnavailable {
		return 0, false
	}
	if seconds, err := strconv.Atoi(r.retryAfter); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second, true
	}
	var refusal struct {
		Reason string `json:"reason"`
	}
	return time.Second, json.Unmarshal(r.answer, &refusal) == nil && refusal.Reason == "consumer_error"
}

const rollRefusedAtMost = 10 * time.Second

func resumeRollSession(t *testing.T, port int, session *rollSession, measurements *rollMeasurements, streamID string) error {
	t.Helper()
	ctx := testwait.Context(t)
	var first time.Time
	for {
		err := registerRollSession(ctx, port, session, measurements, streamID)
		var refused *rollRefusal
		if !errors.As(err, &refused) {
			return err
		}
		wait, again := refused.wait()
		if !again {
			return err
		}
		if first.IsZero() {
			first = time.Now()
		}
		since := time.Since(first)
		if since+wait > rollRefusedAtMost {
			return fmt.Errorf("%w (refused for %s; the test asks again for at most %s)", err, since.Round(time.Millisecond), rollRefusedAtMost)
		}
		t.Logf("the listener asks for the registration of %s again: %v", session.id, err)
		time.Sleep(wait)
	}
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
	args.ProtectedConsumers.ListenerMachineIDs = append(args.ProtectedConsumers.ListenerMachineIDs, machineID)
	probe := testnats.NewRouteProbeUsers(t)
	args.Users = append(args.Users, gcp.NATSUserArgs{Name: "testnats-route-probe", NKey: probe.Probe.NKey, Permissions: &gcp.PermissionsArgs{
		Publish: nats.RulesArgs{Allow: probe.Probe.Publish}, Subscribe: nats.RulesArgs{Allow: probe.Probe.Subscribe},
	}})
	render := renderClusteredHubArgs(t, liveHubKeys{}, args)
	require.Contains(t, render.authConf, "auth_users: [", "the hub's rendered authorization lists no auth_users to add testnats' system user to")
	authConf := strings.Replace(render.authConf, "auth_users: [", fmt.Sprintf("auth_users: [%q, ", probe.SystemName), 1)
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
	cluster := testnats.StartClusterConfigWithRouteProbe(t, 3, authConf+"\nwebsocket: "+string(wsJSON)+"\n", adminSeed, probe)

	seedDir := t.TempDir()
	require.NoError(t, keys.WriteSeeds(seedDir))
	listenerSeedFile := filepath.Join(seedDir, "listener.seed")
	require.NoError(t, os.WriteFile(listenerSeedFile, []byte(listenerSeed), 0o600))
	var publisherReconnects atomic.Int64
	admin := connectHub(t, cluster.URLs(), adminSeed, natsgo.Name("roll-publisher"), natsgo.Timeout(testwait.UntilGiveUp(t)),
		natsgo.SetCustomDialer(giveUpDialer{testwait.Context(t)}),
		natsgo.ReconnectHandler(func(*natsgo.Conn) { publisherReconnects.Add(1) }))
	require.NoError(t, bustest.ProvisionOn(t, admin, 3))
	js, err := admin.JetStream(testnats.MaxWait(t))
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
	_, _, reads := awaitListenerStatus(t, listener, listenerPort, `"status":"healthy"`, `"role":"active"`)
	require.NotZero(t, reads, "no /healthz answer was read while waiting for the roll listener")
	stream := testnats.AwaitStreamCopies(t, js, bus.Stream, 3)
	require.Equal(t, 3, stream.Config.Replicas)
	streamID := stream.Config.Metadata[bus.StreamIDMetadataKey]
	require.NotEmpty(t, streamID)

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
			Thumbprint: base64.RawURLEncoding.EncodeToString(thumbprint), ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8))}
		answers[token] = answer
		sessions = append(sessions, &rollSession{
			id: id, key: key, token: token, held: make(chan *natsgo.Msg, 1), refresh: make(chan struct{}, 1),
		})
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
	measurements := newRollMeasurements()
	ctx := testnats.Context(t)
	for _, session := range sessions {
		session := session
		conn, err := natsgo.Connect("wss://nats.internal.example:443/", natsgo.Secure(tlsConfig),
			natsgo.SetCustomDialer(fixedNameDialer{ctx: ctx, address: route.listener.Addr().String(), otherNames: &otherNames}),
			natsgo.SkipHostLookup(), natsgo.IgnoreDiscoveredServers(), natsgo.Name("roll-"+session.id),
			natsgo.UserJWT(func() (string, error) { return "-", nil }, func(nonce []byte) ([]byte, error) {
				p, err := cipherclient.ConnectionProof(session.key, session.token, string(nonce))
				return []byte(p), err
			}), natsgo.Token(session.token), natsgo.MaxReconnects(-1), natsgo.ReconnectWait(100*time.Millisecond), natsgo.Timeout(testwait.UntilGiveUp(t)),
			natsgo.IgnoreAuthErrorAbort(), natsgo.DisconnectErrHandler(func(*natsgo.Conn, error) { session.disconnected() }),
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
			if err := conn.FlushWithContext(ctx); err != nil {
				measurements.recordReplyFailure()
				return
			}
			measurements.recordDone(session.id, seq)
		})
		require.NoError(t, err)
		require.NoError(t, conn.FlushWithContext(ctx), "the flush of WSS session %s's subscription", session.id)
	}
	if !t.Run("register sessions", func(t *testing.T) {
		for _, session := range sessions {
			t.Run(session.id, func(t *testing.T) {
				t.Parallel()
				require.NoError(t, registerRollSession(testwait.Context(t), listenerPort, session, nil, ""))
				name, ok := bus.SessionConsumerName(session.id)
				require.True(t, ok)
				testnats.AwaitConsumerCopies(t, js, bus.Stream, name, 3)
			})
		}
	}) {
		return
	}
	for _, session := range sessions {
		session.runRegistration(t, listenerPort, streamID, measurements)
	}

	publishNumber := 0
	publish := func(session *rollSession, phase string) uint64 {
		t.Helper()
		item, data := rollEnvelope(session.id, publishNumber)
		publishNumber++
		ack, err := js.Publish(item.Topic, data, natsgo.MsgId(item.EventID), natsgo.Context(ctx))
		require.NoError(t, err, "publish for %s %s", session.id, phase)
		require.NotNil(t, ack, "publish for %s %s", session.id, phase)
		measurements.recordPublish(session.id, ack)
		return ack.Sequence
	}
	publishRound := func(phase string) {
		t.Helper()
		for _, session := range sessions {
			publish(session, phase)
		}
	}
	readHeld := func(session *rollSession, seq uint64) *natsgo.Msg {
		t.Helper()
		for {
			select {
			case msg := <-session.held:
				if msg.Header.Get("Envoy-Stream-Seq") == strconv.FormatUint(seq, 10) {
					return msg
				}
			case <-ctx.Done():
				t.Fatalf("the acknowledged frame %d did not reach WSS session %s", seq, session.id)
			}
		}
	}
	awaitDelivered := func(phase string) {
		t.Helper()
		testwait.Until(t, "every acknowledged message to complete delivery "+phase, func() (string, bool) {
			missing, complete := measurements.allAcknowledgedDelivered()
			return fmt.Sprintf("%d not delivered", missing), complete
		})
	}
	awaitDurable := func(name, what string, holds func(*natsgo.ConsumerInfo) bool) {
		t.Helper()
		testwait.Until(t, what, func() (string, bool) {
			info, err := js.ConsumerInfo(bus.Stream, name, natsgo.Context(ctx))
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("delivered %d, acknowledged %d, %d to acknowledge, %d to deliver",
				info.Delivered.Stream, info.AckFloor.Stream, info.NumAckPending, info.NumPending), holds(info)
		})
	}
	control := sessions[0]
	control.holdNext.Store(true)
	controlSeq := publish(control, "before the control")
	held := readHeld(control, controlSeq)
	name, ok := bus.SessionConsumerName(control.id)
	require.True(t, ok)
	awaitDurable(name, "the durable to hold the control message unacknowledged", func(info *natsgo.ConsumerInfo) bool {
		return info.Delivered.Stream >= controlSeq && info.NumAckPending > 0 && info.AckFloor.Stream < controlSeq
	})
	control.holdNext.Store(false)
	require.NoError(t, held.Respond([]byte("done")))
	require.NoError(t, control.conn.FlushWithContext(ctx))
	measurements.recordDone(control.id, controlSeq)
	awaitDurable(name, "the durable to acknowledge after done", func(info *natsgo.ConsumerInfo) bool {
		return info.AckFloor.Stream >= controlSeq
	})

	publishRound("before the roll")
	awaitDelivered("before the roll")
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
		pending := victims[0]
		pending.holdNext.Store(true)
		pendingSeq := publish(pending, fmt.Sprintf("just before stopping member %d", i))
		readHeld(pending, pendingSeq)
		pending.holdNext.Store(false)
		route.set(i, "")
		server.Stop(t)
		if t.Failed() {
			return
		}
		testwait.Until(t, fmt.Sprintf("the sessions on member %d to reconnect", i), func() (string, bool) {
			for _, session := range victims {
				if session.reconnects.Load() <= beforeReconnects[session.id] || !session.conn.IsConnected() {
					return fmt.Sprintf("%s is %s", session.id, session.conn.Status()), false
				}
			}
			return "", true
		})
		testnats.AwaitStreamLeader(t, js, bus.Stream, server.Name())
		publishRound(fmt.Sprintf("while member %d is stopped", i))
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
					require.NoError(t, session.conn.FlushWithContext(testnats.Context(t)))
					require.NoError(t, resumeRollSession(t, listenerPort, session, measurements, streamID))
				})
			}
		}) {
			return
		}
		publishRound(fmt.Sprintf("after restarting member %d", i))
		awaitDelivered(fmt.Sprintf("after restarting member %d", i))
		first := testwait.Until(t, fmt.Sprintf("every session to finish a frame after member %d restarted", i), func() (map[string]time.Time, bool) {
			return measurements.firstAfter(sessions, restartedAt)
		})
		for _, session := range sessions {
			gap := first[session.id].Sub(restartedAt)
			if gap > worstGap {
				worstGap = gap
			}
			t.Logf("member=%d session=%s first_done_after_restart=%s reconnects=%d", i, session.id, gap, session.reconnects.Load())
		}
	}
	missing, _ := measurements.allAcknowledgedDelivered()
	require.Zero(t, missing)
	for _, session := range sessions {
		floor := measurements.lastAcknowledged(session.id)
		require.Positive(t, floor)
		name, ok := bus.SessionConsumerName(session.id)
		require.True(t, ok)
		awaitDurable(name, fmt.Sprintf("session %s's durable to acknowledge through %d", session.id, floor), func(info *natsgo.ConsumerInfo) bool {
			return info.AckFloor.Stream >= floor && info.NumAckPending == 0 && info.NumPending == 0
		})
	}

	measurements.mu.Lock()
	defer measurements.mu.Unlock()
	require.Empty(t, measurements.bad)
	require.Zero(t, measurements.dupeAcks, "each publish used a new message ID")
	require.Zero(t, otherNames.Load(), "a client dialed another name than the one it was given")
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
	t.Logf("pubacks=%d duplicates=%d ambiguous_arrivals=%d reply_failures=%d publisher_reconnects=%d WSS_reconnect_distribution=%v max_reconnects=%d servers=%d longest_disconnected=%s longest_restart_to_done=%s longest_post_restart_inter_done_gap=%s",
		len(measurements.acked), duplicates, ambiguous,
		measurements.replyFailures, publisherReconnects.Load(), distribution, maxReconnects, len(cluster.Servers), longestDown, worstGap, longestPostRestartInterDoneGap)
}
