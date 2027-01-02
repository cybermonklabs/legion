package relay

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/envoysettings"
)

const (
	testSession = "ses_relay"
	testDeliver = "notifications.envoy.deliver.ses_relay"
	testReply   = "notifications.envoy.relayreply.edge.nonce.ses_relay.ack"
)

type wireRequest struct {
	Op      string `json:"op"`
	SID     *int64 `json:"sid"`
	Subject string `json:"subject"`
	Data    []byte `json:"data"`
}

type brokerIdentity struct{}

func (brokerIdentity) Token(context.Context) (string, string, error) {
	return "fixture-subject-token", "urn:ietf:params:oauth:token-type:jwt", nil
}

func (brokerIdentity) Describe() string { return "test relay identity" }

func brokerFor(t *testing.T) *cipherclient.Client {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var trades atomic.Int64
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/oauth/token" || req.FormValue("session") != testSession {
			t.Error("broker trade did not name the relay session")
			http.Error(w, "wrong trade", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"access_token":"fixture-relay-%d","token_type":"DPoP","expires_in":3600}`, trades.Add(1))
	}))
	t.Cleanup(broker.Close)
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(broker.URL), Key: key, Subject: brokerIdentity{},
		Session: testSession, NoLauncherCredential: true, HTTP: broker.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func relayServer(t *testing.T, liveView bool, serve func(*websocket.Conn, *http.Request)) *httptest.Server {
	t.Helper()
	upgrader := websocket.Upgrader{Subprotocols: []string{"envoy-relay.v1"}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.EscapedPath() != "/v1/sessions/ses_relay/relay" {
			t.Errorf("unexpected relay request: %s %s", req.Method, req.URL.EscapedPath())
			http.NotFound(w, req)
			return
		}
		if !strings.HasPrefix(req.Header.Get("Authorization"), "DPoP fixture-relay-") || req.Header.Get("DPoP") == "" {
			t.Error("upgrade did not present a DPoP-signed session credential")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		headers := http.Header{}
		if liveView {
			headers.Set("Envoy-Relay-Live-View", "true")
		}
		conn, err := upgrader.Upgrade(w, req, headers)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer conn.Close()
		serve(conn, req)
	}))
	t.Cleanup(server.Close)
	return server
}

func relaySettings(t *testing.T, address string) envoysettings.Settings {
	t.Helper()
	values := map[string]string{"ENVOY_URL": address, "ENVOY_TOKEN": "fixture-http-only"}
	settings, err := envoysettings.Load(func(key string) (string, bool) {
		value, ok := values[key]
		return value, ok
	}, filepath.Join(t.TempDir(), "envoy.json"))
	if err != nil {
		t.Fatal(err)
	}
	return settings
}

func newRelay(t *testing.T, server *httptest.Server) *Relay {
	t.Helper()
	r, err := New(relaySettings(t, server.URL), testSession, brokerFor(t))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func runRelay(t *testing.T, r *Relay) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan error, 1)
	go func() { stopped <- r.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-stopped:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("Run on cancellation returned %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("Run did not stop on cancellation")
		}
		if r.Connected() || r.LiveView() {
			t.Error("a stopped relay still reports an open socket")
		}
	})
}

func flushRelay(t *testing.T, r *Relay) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := r.Flush(ctx); err != nil {
		t.Fatal(err)
	}
}

func receive[T any](t *testing.T, items <-chan T) T {
	t.Helper()
	select {
	case item, ok := <-items:
		if !ok {
			t.Fatal("channel closed before the relay answered")
		}
		return item
	case <-time.After(7 * time.Second):
		t.Fatal("the relay did not answer")
		var zero T
		return zero
	}
}

func expectRequest(t *testing.T, conn *websocket.Conn, op, subject string) wireRequest {
	t.Helper()
	var req wireRequest
	if err := conn.ReadJSON(&req); err != nil {
		t.Errorf("read %s: %v", op, err)
		return req
	}
	if req.Op != op || req.Subject != subject {
		t.Errorf("got %s %q, want %s %q", req.Op, req.Subject, op, subject)
	}
	return req
}

func sendJSON(t *testing.T, conn *websocket.Conn, frame map[string]any) {
	t.Helper()
	if err := conn.WriteJSON(frame); err != nil {
		t.Errorf("send relay frame: %v", err)
	}
}

func serveControls(conn *websocket.Conn) {
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
	}
}

func TestDeliversFramesAndPublishesReceipts(t *testing.T) {
	t.Parallel()
	receipts := make(chan []byte, 1)
	server := relayServer(t, false, func(conn *websocket.Conn, _ *http.Request) {
		req := expectRequest(t, conn, "sub", testDeliver)
		sendJSON(t, conn, map[string]any{
			"op": "msg", "sid": req.SID, "subject": testDeliver, "reply": testReply,
			"headers": map[string][]string{"Envoy-Subject": {"notifications.agent.ses_relay", "second"}},
			"data":    "AP8K",
		})
		receipts <- expectRequest(t, conn, "pub", testReply).Data
		serveControls(conn)
	})
	r := newRelay(t, server)
	if r.Connected() {
		t.Fatal("relay is connected before Run")
	}
	if err := r.Subscribe(testDeliver); err != nil {
		t.Fatal(err)
	}
	runRelay(t, r)
	frame := receive(t, r.Frames())
	if frame.Subject != testDeliver || frame.Reply != testReply || !bytes.Equal(frame.Data, []byte{0, 255, 10}) ||
		strings.Join(frame.Header["Envoy-Subject"], ",") != "notifications.agent.ses_relay,second" {
		t.Fatalf("unexpected relay frame: %+v", frame)
	}
	flushRelay(t, r)
	if !r.Connected() {
		t.Fatal("relay is disconnected after the pong")
	}
	if err := r.Publish(frame.Reply, []byte("done")); err != nil {
		t.Fatal(err)
	}
	if receipt := receive(t, receipts); string(receipt) != "done" {
		t.Fatalf("listener got %q, want done", receipt)
	}
	flushRelay(t, r)
}

func TestReportsServerRefusalsOnTheirOwnOperation(t *testing.T) {
	t.Parallel()
	const anotherSession = "notifications.envoy.deliver.ses_other"
	const arbitraryPublish = "notifications.github.acme.repo"
	server := relayServer(t, false, func(conn *websocket.Conn, _ *http.Request) {
		req := expectRequest(t, conn, "sub", anotherSession)
		sendJSON(t, conn, map[string]any{"op": "err", "sid": req.SID, "code": "subject_not_granted"})
		expectRequest(t, conn, "pub", arbitraryPublish)
		sendJSON(t, conn, map[string]any{"op": "err", "code": "publish_not_granted"})
		expectRequest(t, conn, "sub", testDeliver)
		serveControls(conn)
	})
	r := newRelay(t, server)
	runRelay(t, r)
	flushRelay(t, r)
	var refusal *RefusalError
	if err := r.Subscribe(anotherSession); !errors.As(err, &refusal) || refusal.Code != "subject_not_granted" || refusal.Subject != anotherSession {
		t.Fatalf("Subscribe returned %v, want the listener's subject refusal", err)
	}
	if err := r.Publish(arbitraryPublish, []byte("done")); !errors.As(err, &refusal) || refusal.Code != "publish_not_granted" || refusal.Subject != arbitraryPublish {
		t.Fatalf("Publish returned %v, want the listener's publication refusal", err)
	}
	if err := r.Subscribe(testDeliver); err != nil {
		t.Fatal(err)
	}
	flushRelay(t, r)
}

func TestReconnectRestoresSubscription(t *testing.T) {
	t.Parallel()
	var connections atomic.Int32
	server := relayServer(t, false, func(conn *websocket.Conn, _ *http.Request) {
		opened := connections.Add(1)
		req := expectRequest(t, conn, "sub", testDeliver)
		sendJSON(t, conn, map[string]any{
			"op": "msg", "sid": req.SID, "subject": testDeliver, "headers": map[string][]string{},
			"data": []byte(strconv.Itoa(int(opened))),
		})
		if opened > 1 {
			serveControls(conn)
		}
	})
	r := newRelay(t, server)
	if err := r.Subscribe(testDeliver); err != nil {
		t.Fatal(err)
	}
	runRelay(t, r)
	for _, want := range []string{"1", "2"} {
		if got := string(receive(t, r.Frames()).Data); got != want {
			t.Fatalf("message on connection %s = %q", want, got)
		}
	}
	flushRelay(t, r)
}

func TestReadsTwoMiBAndDropsLargerFrames(t *testing.T) {
	t.Parallel()
	server := relayServer(t, false, func(conn *websocket.Conn, _ *http.Request) {
		req := expectRequest(t, conn, "sub", testDeliver)
		for _, size := range []int{2<<20 + 1, 2 << 20} {
			data, err := json.Marshal(map[string]any{
				"op": "msg", "sid": req.SID, "subject": testDeliver, "headers": map[string][]string{},
				"data": []byte(strconv.Itoa(size)),
			})
			if err != nil {
				t.Error(err)
				return
			}
			data = append(data, bytes.Repeat([]byte{' '}, size-len(data))...)
			if err := conn.WriteMessage(websocket.TextMessage, data); err != nil {
				t.Errorf("write %d-byte frame: %v", size, err)
				return
			}
		}
		serveControls(conn)
	})
	r := newRelay(t, server)
	if err := r.Subscribe(testDeliver); err != nil {
		t.Fatal(err)
	}
	runRelay(t, r)
	if got := string(receive(t, r.Frames()).Data); got != "2097152" {
		t.Fatalf("the first delivered message says %q, want the frame of exactly 2 MiB", got)
	}
	flushRelay(t, r)
}

func TestCloseCodesAndSlowConsumerRecover(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		code  int
		why   string
		fresh bool
	}{
		{4401, "credential_expired", true},
		{4403, "credential_refused", true},
		{1013, "slow_consumer", false},
	} {
		t.Run(tc.why, func(t *testing.T) {
			t.Parallel()
			var opened atomic.Int32
			auth := make(chan string, 2)
			server := relayServer(t, false, func(conn *websocket.Conn, req *http.Request) {
				attempt := opened.Add(1)
				auth <- req.Header.Get("Authorization")
				if attempt == 1 {
					expectRequest(t, conn, "pub", testReply)
					if err := conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(tc.code, tc.why), time.Now().Add(time.Second)); err != nil {
						t.Errorf("send close: %v", err)
					}
				} else {
					serveControls(conn)
				}
			})
			r := newRelay(t, server)
			runRelay(t, r)
			flushRelay(t, r)
			first := receive(t, auth)
			var closed *CloseError
			if err := r.Publish(testReply, []byte("done")); !errors.As(err, &closed) || closed.Code != tc.code || closed.Reason != tc.why {
				t.Fatalf("Publish returned %v, want close %d %s", err, tc.code, tc.why)
			}
			if tc.code != 4401 && r.Connected() {
				t.Error("a relay waiting to reconnect reports connected")
			}
			if got := receive(t, auth); (got != first) != tc.fresh {
				t.Fatalf("credential changed after %s: %t, want %t", tc.why, got != first, tc.fresh)
			}
			flushRelay(t, r)
		})
	}
}

func TestBearerOnlyReturnsTypedRefusalWithoutDialing(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer server.Close()
	var refused *CredentialError
	if _, err := New(relaySettings(t, server.URL), testSession, nil); !errors.As(err, &refused) {
		t.Fatalf("New returned %v, want a typed refusal for a bearer-only terminal", err)
	}
	if requests.Load() != 0 {
		t.Fatal("relay contacted the listener with only ENVOY_TOKEN configured")
	}
}

func TestLiveViewAdvertised(t *testing.T) {
	t.Parallel()
	published := make(chan []byte, 1)
	server := relayServer(t, true, func(conn *websocket.Conn, _ *http.Request) {
		published <- expectRequest(t, conn, "pub", "agentstream.ses_relay.frames").Data
		expectRequest(t, conn, "pub", "agentstream.ses_other.frames")
		sendJSON(t, conn, map[string]any{"op": "err", "code": "publish_not_granted"})
		serveControls(conn)
	})
	r := newRelay(t, server)
	runRelay(t, r)
	flushRelay(t, r)
	if !r.LiveView() {
		t.Fatal("the relay did not read the live-view grant from the upgrade response")
	}
	if err := r.Publish("agentstream.ses_relay.frames", []byte(`{"seq":1}`)); err != nil {
		t.Fatal(err)
	}
	if got := string(receive(t, published)); got != `{"seq":1}` {
		t.Fatalf("live-view body = %q", got)
	}
	var refusal *RefusalError
	if err := r.Publish("agentstream.ses_other.frames", []byte(`{"seq":1}`)); !errors.As(err, &refusal) || refusal.Code != "publish_not_granted" {
		t.Fatalf("another session's live-view publish returned %v, want publish_not_granted", err)
	}
}

func TestOldListenerDoesNotReceiveLiveViewProbe(t *testing.T) {
	t.Parallel()
	wire := make(chan []byte, 1)
	server := relayServer(t, false, func(conn *websocket.Conn, _ *http.Request) {
		if _, data, err := conn.ReadMessage(); err == nil {
			wire <- data
			sendJSON(t, conn, map[string]any{"op": "err", "code": "publish_not_granted"})
			serveControls(conn)
		}
	})
	r := newRelay(t, server)
	runRelay(t, r)
	flushRelay(t, r)
	if r.LiveView() {
		t.Fatal("a 101 with no capability header was treated as a live-view grant")
	}
	var refusal *RefusalError
	if err := r.Publish("agentstream.ses_relay.frames", []byte(`{"seq":1}`)); !errors.As(err, &refusal) || refusal.Code != "publish_not_granted" {
		t.Fatalf("live-view publish on the old listener returned %v, want publish_not_granted", err)
	}
	flushRelay(t, r)
	select {
	case data := <-wire:
		t.Fatalf("the client sent a live-view frame to an old listener: %s", data)
	default:
	}
}

func TestFlushWaitsForThePong(t *testing.T) {
	t.Parallel()
	ping := make(chan string, 1)
	release := make(chan struct{})
	server := relayServer(t, false, func(conn *websocket.Conn, _ *http.Request) {
		conn.SetPingHandler(func(data string) error {
			ping <- data
			select {
			case <-release:
			case <-t.Context().Done():
				return io.EOF
			}
			return conn.WriteControl(websocket.PongMessage, []byte(data), time.Now().Add(time.Second))
		})
		serveControls(conn)
	})
	r := newRelay(t, server)
	runRelay(t, r)
	result := make(chan error, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	go func() { result <- r.Flush(ctx) }()
	select {
	case <-ping:
	case err := <-result:
		close(release)
		t.Fatalf("Flush returned %v without sending a ping", err)
	case <-ctx.Done():
		close(release)
		t.Fatal("Flush did not send a ping")
	}
	select {
	case err := <-result:
		close(release)
		t.Fatalf("Flush returned %v before receiving the pong", err)
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	if err := receive(t, result); err != nil {
		t.Fatal(err)
	}
}

func silentHandler(t *testing.T) (http.Handler, <-chan struct{}) {
	t.Helper()
	asked := make(chan struct{}, 8)
	return http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		asked <- struct{}{}
		select {
		case <-req.Context().Done():
		case <-t.Context().Done():
		}
	}), asked
}

func TestAnUpgradeTheListenerNeverAnswersEndsAtTwentySecondsOnTheRelaysClock(t *testing.T) {
	t.Parallel()
	handler, asked := silentHandler(t)
	silent := httptest.NewServer(handler)
	t.Cleanup(silent.Close)
	r := newRelay(t, silent)
	c := fakeClock(r)
	runRelay(t, r)
	receive(t, asked)
	onlyArmed(t, c, "the bound of the upgrade the listener does not answer", handshakeLimit)
	c.Advance(handshakeLimit)
	onlyArmed(t, c, "the wait after the unanswered upgrade", time.Second)
	err := r.Publish(testReply, []byte("done"))
	if err == nil || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "did not answer the WebSocket upgrade within 20s") {
		t.Fatalf("Publish after the unanswered upgrade = %v, want the upgrade that passed its 20s", err)
	}
	c.Advance(time.Second)
	receive(t, asked)
}

func TestATradeTheBrokerNeverAnswersEndsAtTwentySecondsOnTheRelaysClock(t *testing.T) {
	t.Parallel()
	handler, asked := silentHandler(t)
	l := newListener(t, nil, nil)
	r, err := New(relaySettings(t, l.server.URL), testSession, brokerServing(t, handler))
	if err != nil {
		t.Fatal(err)
	}
	c := fakeClock(r)
	runRelay(t, r)
	receive(t, asked)
	onlyArmed(t, c, "the bound of the trade the broker does not answer", handshakeLimit)
	c.Advance(handshakeLimit)
	onlyArmed(t, c, "the broker's wait after the unanswered trade", 5*time.Second)
	var trade *tradeError
	if err := r.Publish(testReply, []byte("done")); !errors.As(err, &trade) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Publish after the unanswered trade = %v, want the trade that passed its 20s", err)
	}
	l.none(t, "after the unanswered trade")
	c.Advance(5 * time.Second)
	receive(t, asked)
}

func proofOrigin(t *testing.T, proof string) string {
	t.Helper()
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		t.Errorf("the DPoP proof has %d parts, want 3", len(parts))
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		HTU string `json:"htu"`
	}
	if err == nil {
		err = json.Unmarshal(payload, &claims)
	}
	htu, parseErr := url.Parse(claims.HTU)
	if err != nil || parseErr != nil {
		t.Errorf("the DPoP proof names no URL: %v %v", err, parseErr)
		return ""
	}
	return htu.Scheme + "://" + htu.Host
}

func originListener(t *testing.T, refusal string, origins *atomic.Pointer[[]string]) (*httptest.Server, <-chan struct{}) {
	t.Helper()
	behind := relayServer(t, false, func(conn *websocket.Conn, _ *http.Request) { serveControls(conn) })
	target, err := url.Parse(behind.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	refused := make(chan struct{}, 8)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !slices.Contains(*origins.Load(), proofOrigin(t, req.Header.Get("DPoP"))) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, refusal)
			refused <- struct{}{}
			return
		}
		proxy.ServeHTTP(w, req)
	}))
	t.Cleanup(listener.Close)
	return listener, refused
}

func TestAnUpgradeRefusedForItsProofNamesTheListenersOriginSettingsAndTheURLItProvedFor(t *testing.T) {
	t.Parallel()
	var origins atomic.Pointer[[]string]
	elsewhere := []string{"https://listener.example", "https://listener-internal.example"}
	origins.Store(&elsewhere)
	listener, refused := originListener(t, `{"error":"unauthorized"}`, &origins)
	r := newRelay(t, listener)
	c := fakeClock(r)
	runRelay(t, r)
	receive(t, refused)
	onlyArmed(t, c, "the wait after the upgrade refused for its proof", time.Second)
	err := r.Publish(testReply, []byte("done"))
	var upgrade *UpgradeError
	if !errors.As(err, &upgrade) || upgrade.Status != http.StatusUnauthorized {
		t.Fatalf("Publish after the refused upgrade = %v, want the upgrade refused with HTTP 401", err)
	}
	provedFor := listener.URL + "/v1/sessions/" + testSession + "/relay"
	for _, want := range []string{"ENVOY_PUBLIC_URL", "ENVOY_PROOF_ORIGINS", provedFor, "must be " + listener.URL + ","} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refused upgrade's error %q does not name %q", err, want)
		}
	}
	here := append(slices.Clone(elsewhere), listener.URL)
	origins.Store(&here)
	c.Advance(time.Second)
	settle(t, c)
}

func TestAnUpgradeRefusedForATokenNoLongerActiveDoesNotBlameTheProof(t *testing.T) {
	t.Parallel()
	var origins atomic.Pointer[[]string]
	origins.Store(&[]string{})
	listener, refused := originListener(t, `{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"unauthorized"}`, &origins)
	r := newRelay(t, listener)
	c := fakeClock(r)
	runRelay(t, r)
	receive(t, refused)
	onlyArmed(t, c, "the wait after the upgrade refused for its token", time.Second)
	err := r.Publish(testReply, []byte("done"))
	var upgrade *UpgradeError
	if !errors.As(err, &upgrade) || upgrade.Status != http.StatusUnauthorized {
		t.Fatalf("Publish after the refused upgrade = %v, want the upgrade refused with HTTP 401", err)
	}
	if text := err.Error(); strings.Contains(text, "ENVOY_PROOF_ORIGINS") || strings.Contains(text, "ENVOY_PUBLIC_URL") {
		t.Fatalf("the error of an upgrade refused for a token no longer active names the proof settings: %q", text)
	}
}
