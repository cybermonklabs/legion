package envoyops_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/clikit/problem"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

const (
	ownerA     = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	ownerB     = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	recipientX = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	recipientY = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	recipientZ = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
	brokerJWT  = "example-envoy-listener-access-token"
	teamTopic  = "notifications.team.infra.all"
)

type wireRequest struct {
	method, path, auth string
	gets               int
	body               []byte
}

type wireLog struct {
	base   http.RoundTripper
	socket func() int
	mu     sync.Mutex
	fail   map[string]int
	log    []wireRequest
}

func (w *wireLog) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
		_ = r.Body.Close()
	}
	out := r.Clone(r.Context())
	out.Body = io.NopCloser(bytes.NewReader(body))
	gets := 0
	if w.socket != nil {
		gets = w.socket()
	}
	route := r.Method + " " + r.URL.Path
	w.mu.Lock()
	w.log = append(w.log, wireRequest{method: r.Method, path: r.URL.Path, auth: r.Header.Get("Authorization"), gets: gets, body: body})
	fail := w.fail[route] > 0
	if fail {
		w.fail[route]--
	}
	w.mu.Unlock()
	if fail {
		return nil, errors.New("dial tcp: connection refused before any byte")
	}
	return w.base.RoundTrip(out)
}

func (w *wireLog) writes(path string) []wireRequest {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []wireRequest
	for _, r := range w.log {
		if r.path == path {
			out = append(out, r)
		}
	}
	return out
}

type brokerGate struct {
	mu      sync.Mutex
	hold    chan struct{}
	arrived chan struct{}
	only    string
	status  int
	trades  []string
}

func newBrokerGate(t *testing.T, r *envoyopstest.Rig) *brokerGate {
	t.Helper()
	target, err := url.Parse(r.Broker.Lookup(cipherclient.BrokerURLVar))
	if err != nil {
		t.Fatal(err)
	}
	g := &brokerGate{arrived: make(chan struct{}, 64)}
	proxy := httputil.NewSingleHostReverseProxy(target)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		form, _ := url.ParseQuery(string(body))
		g.mu.Lock()
		g.trades = append(g.trades, form.Get("session"))
		hold, only, status := g.hold, g.only, g.status
		g.mu.Unlock()
		select {
		case g.arrived <- struct{}{}:
		default:
		}
		if hold != nil {
			select {
			case <-hold:
			case <-req.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case status != 0:
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":"server_error","error_description":"the gate answers `+http.StatusText(status)+`"}`)
			return
		case only != "" && form.Get("session") != only:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"this identity has no login for that session"}`)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		req.ContentLength = int64(len(body))
		proxy.ServeHTTP(w, req)
	}))
	t.Cleanup(func() {
		g.mu.Lock()
		if g.hold != nil {
			select {
			case <-g.hold:
			default:
				close(g.hold)
			}
		}
		g.mu.Unlock()
		server.Close()
	})
	r.Env[cipherclient.BrokerURLVar] = server.URL
	return g
}

func (g *brokerGate) holdTrades() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hold = make(chan struct{})
}

func (g *brokerGate) release() {
	g.mu.Lock()
	defer g.mu.Unlock()
	close(g.hold)
}

type run struct {
	t         *testing.T
	r         *envoyopstest.Rig
	wire      *wireLog
	transport *http.Transport
	gate      *brokerGate
	ops       *envoyops.Ops
	value     any
	err       error
	took      time.Duration
}

const (
	kindNone     = "none"
	kindProgram  = "program"
	kindTerminal = "terminal"
	kindHarness  = "harness"
)

func sessionsJSON(ids ...string) string {
	rows := make([]string, len(ids))
	for i, id := range ids {
		rows[i] = `{"session_id":"` + id + `","state":"connected"}`
	}
	return "[" + strings.Join(rows, ",") + "]"
}

func newRun(t *testing.T, kind string, reads ...agentsockettest.Answer) *run {
	t.Helper()
	c := &run{t: t, r: envoyopstest.New(t)}
	switch kind {
	case kindProgram, kindTerminal:
		c.r.WithSocket(t, "", reads...)
	case kindHarness:
		c.r.WithSocket(t, "go-harness", reads...)
	}
	c.r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Receipt: true})
	c.r.Listener.Script(http.MethodPost, "/v1/messages/publish", listenerclienttest.Answer{Body: `{"event_id":"e-pub","recipients":1}`})
	c.r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Body: sessionsJSON(recipientX, recipientY, recipientZ)})
	if c.r.Socket != nil {
		c.r.Socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: `{"added":["` + teamTopic + `"],"already":[],"refused":[],"warnings":[]}`})
		c.r.Socket.Script(http.MethodPost, "/unsubscribe", agentsockettest.Answer{Body: `{"removed":["` + teamTopic + `"],"kept":[]}`})
		c.r.Socket.Script(http.MethodPost, "/role", agentsockettest.Answer{Body: `{"role":"infra-lead","warnings":[]}`})
		c.r.Socket.Script(http.MethodGet, "/inbox", agentsockettest.Answer{Body: `{"messages":[]}`})
	}
	c.wire = &wireLog{base: http.DefaultTransport, fail: map[string]int{}}
	if socket := c.r.Socket; socket != nil {
		c.wire.socket = func() int { return len(c.r.SocketRequests("/session")) }
	}
	return c
}

func (c *run) refuseFirstDial() {
	var dials atomic.Int32
	transport := http.DefaultTransport.(*http.Transport).Clone()
	dialer := &net.Dialer{}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if dials.Add(1) == 1 {
			return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
		}
		return dialer.DialContext(ctx, network, address)
	}
	c.transport = transport
}

func (c *run) open() {
	c.t.Helper()
	config := c.r.Config()
	config.Transport = c.wire
	if c.transport != nil {
		config.Transport = c.transport
	}
	ops, err := envoyops.New(config)
	if err != nil {
		c.t.Fatalf("New: %v", err)
	}
	c.ops = ops
}

func (c *run) gated() *brokerGate {
	if c.gate == nil {
		c.gate = newBrokerGate(c.t, c.r)
	}
	return c.gate
}

func exitOf(err error) int {
	switch {
	case err == nil:
		return 0
	case envoyops.Problem(err).Applied == problem.AppliedUnknown:
		return 75
	}
	return 1
}

func harnessAssigned(session string) agentsockettest.Answer {
	return envoyopstest.SocketSession(session, `,"turn_mode":"assigned"`)
}

func grantMember(route, destination, delivery string) string {
	return `,"reply_grant":{"recipient":"` + ownerA + `","delivery":"` + delivery + `","route":"` + route + `","destination":"` + destination + `"}`
}

func harnessMessage(session, grant string) agentsockettest.Answer {
	return envoyopstest.SocketSession(session, `,"turn_mode":"message"`+grant)
}

func referenceGrantKey(route, destination, delivery string) string {
	data, _ := json.Marshal([]string{"answer/v1", ownerA, delivery, route, destination})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16])
}

func ofKind(kind, session, extra string) agentsockettest.Answer {
	if kind == kindHarness {
		extra += `,"turn_mode":"assigned"`
	}
	return envoyopstest.SocketSession(session, extra)
}

func refusal(status int, code, detail string) agentsockettest.Answer {
	return agentsockettest.Answer{Status: status, Body: `{"code":"` + code + `","error":"` + detail + `"}`}
}

func turnOver() agentsockettest.Answer {
	return refusal(http.StatusConflict, "turn_over", "the turn is over")
}

func sendTo(target, key string) func(*run) {
	return func(c *run) {
		c.value, c.err = c.ops.Send(c.t.Context(), envoyops.SendInput{Session: target, Message: envoyops.Message{Text: "m", IdempotencyKey: key}})
	}
}

func publishTo(topic, key string) func(*run) {
	return func(c *run) {
		c.value, c.err = c.ops.Publish(c.t.Context(), envoyops.PublishInput{Topic: topic, Message: envoyops.Message{Text: "m", IdempotencyKey: key}})
	}
}

func broadcastAll(c *run) {
	c.value, c.err = c.ops.Broadcast(c.t.Context(), envoyops.BroadcastInput{AllMachines: true, Message: envoyops.Message{Text: "m"}})
}

func previewAll(c *run) {
	c.value, c.err = c.ops.PreviewBroadcast(c.t.Context(), envoyops.BroadcastInput{AllMachines: true, Message: envoyops.Message{Text: "m"}})
}

func followTopics(topics ...string) func(*run) {
	return func(c *run) { c.value, c.err = c.ops.Follow(c.t.Context(), topics) }
}

func unfollowTopics(topics ...string) func(*run) {
	return func(c *run) {
		c.value, c.err = c.ops.Unfollow(c.t.Context(), envoyops.UnfollowInput{Topics: topics, All: len(topics) == 0})
	}
}

func claimRole(role string) func(*run) {
	return func(c *run) { c.value, c.err = c.ops.ClaimRole(c.t.Context(), role) }
}

func readInbox(c *run) { c.value, c.err = c.ops.Inbox(c.t.Context(), 10) }

func viewSelf(c *run) { c.value, c.err = c.ops.ViewSelf(c.t.Context()) }

func listSessions(c *run) {
	c.value, c.err = c.ops.ListSessions(c.t.Context(), envoyops.SessionFilter{}, 20)
}

func (c *run) bodies(path string) []map[string]any {
	var out []map[string]any
	for _, request := range c.r.Requests(path) {
		var decoded map[string]any
		if err := json.Unmarshal(request.Body, &decoded); err != nil {
			c.t.Fatalf("%s body %q: %v", path, request.Body, err)
		}
		out = append(out, decoded)
	}
	return out
}

func firstBody(c *run, path string) map[string]any {
	bodies := c.bodies(path)
	if len(bodies) == 0 {
		c.t.Errorf("no %s request reached the listener", path)
		return map[string]any{}
	}
	return bodies[0]
}

func firstHeader(c *run, path string) http.Header {
	requests := c.r.Requests(path)
	if len(requests) == 0 {
		c.t.Errorf("no %s request reached the listener", path)
		return http.Header{}
	}
	return requests[0].Header
}

func (c *run) localPosts() int {
	if c.r.Socket == nil {
		return 0
	}
	n := 0
	for _, request := range c.r.Socket.Requests() {
		if request.Method == http.MethodPost {
			n++
		}
	}
	return n
}

func (c *run) trades() []string {
	if c.gate != nil {
		c.gate.mu.Lock()
		defer c.gate.mu.Unlock()
		return append([]string(nil), c.gate.trades...)
	}
	return c.r.Broker.Sessions()
}

func (c *run) problem() problem.Problem {
	if c.err == nil {
		return problem.Problem{}
	}
	return envoyops.Problem(c.err)
}

func (c *run) within(d time.Duration, f func(*run)) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		f(c)
	}()
	select {
	case <-done:
	case <-time.After(d):
		c.t.Fatalf("the operation did not end within %s", d)
	}
}

func onlyTrades(t *testing.T, c *run, session string) {
	t.Helper()
	for _, traded := range c.trades() {
		if traded != session {
			t.Errorf("a trade named %q; want only %s", traded, session)
		}
	}
}

func noBearer(t *testing.T, c *run, token string) {
	t.Helper()
	for _, request := range c.r.Listener.Requests() {
		if strings.Contains(request.Header.Get("Authorization"), token) {
			t.Errorf("%s %s carried the configured bearer", request.Method, request.Path)
		}
	}
}

func holds(t *testing.T, what, text string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(text, secret) {
			t.Errorf("%s holds the secret %q: %s", what, secret, text)
		}
	}
}

func problemText(p problem.Problem) string {
	data, _ := json.Marshal(p)
	return string(data)
}

var _ = context.Background
