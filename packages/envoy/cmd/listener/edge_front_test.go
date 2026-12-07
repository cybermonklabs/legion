package main

// edge_front_test.go holds the edge's front in process, on the edge's own server (newEdgeServer):
// its gate's bucket of each agent token and the bound on the buckets it keeps, the wait of its
// forward for a shared listener that never answers and of a relay socket's open for a hub that
// never answers, and the redirect neither the forward nor the check follows. Dispatch is the
// stand-in of edge_agent_dispatch_test.go, and the shared listener a handler each row writes.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// edgeFront is an edge replica's gate and forward, served on the edge's own server, in front of a
// stand-in shared listener, with a stand-in Dispatch.
type edgeFront struct {
	dispatch *edgeAgentDispatch
	gate     *edgeGate
	forward  *edgeForward
	server   *httptest.Server
	client   *http.Client
	logs     *cmdtest.LockedBuffer
}

// newEdgeFront is an edge front forwarding to upstream, whose relay socket route answers as a
// shared listener's does (relaySocketNotServed), since no row here opens a socket.
func newEdgeFront(t *testing.T, upstream http.Handler) *edgeFront {
	t.Helper()
	shared := httptest.NewServer(upstream)
	t.Cleanup(shared.Close)
	upstreamURL, err := url.Parse(shared.URL)
	if err != nil {
		t.Fatalf("parse the stand-in shared listener's URL: %v", err)
	}
	front := &edgeFront{dispatch: newEdgeAgentDispatch(t), logs: &cmdtest.LockedBuffer{},
		client: &http.Client{Timeout: 30 * time.Second, Transport: http.DefaultTransport.(*http.Transport).Clone()}}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the edge's log:\n%s", front.logs.String())
		}
	})
	logger := logging.NewWithWriter("edge-front", front.logs)
	tokens := agenttoken.New(agenttoken.Options{DispatchURL: front.dispatch.URL(), HTTPClient: &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}})
	front.forward = newEdgeForward(upstreamURL, relaySocketPlatformToken{}, logger)
	front.gate = newEdgeGate(tokens, logger)
	front.server = httptest.NewUnstartedServer(nil)
	front.server.Config = newEdgeServer(front.gate, front.forward, http.HandlerFunc(relaySocketNotServed))
	front.server.Start()
	t.Cleanup(front.server.Close)
	return front
}

// sessions sends GET /v1/sessions with credential's token as its bearer, and answers the status,
// the header and the body, or the request's failure.
func (f *edgeFront) sessions(t *testing.T, credential edgeAgentCredential) (int, http.Header, string, error) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, f.server.URL+"/v1/sessions", nil)
	if err != nil {
		t.Fatalf("build GET /v1/sessions: %v", err)
	}
	request.Header.Set("Authorization", bearerPrefix+credential.token)
	response, err := f.client.Do(request)
	if err != nil {
		return 0, nil, "", err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	return response.StatusCode, response.Header, string(body), err
}

// answeringUpstream is a shared listener that answers every forward 200 with an empty list,
// counting them.
func answeringUpstream(count *atomic.Int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		count.Add(1)
		writeJSON(w, http.StatusOK, map[string]any{"sessions": []any{}})
	})
}

// requireEdgeGateRefusal fails the test unless status, header and body are the gate's refusal of
// reason: status, a Retry-After of at least one second, and listenerwire.EdgeRefusal naming reason.
func requireEdgeGateRefusal(t *testing.T, what string, status int, header http.Header, body string, wantStatus int, reason string) {
	t.Helper()
	var refusal listenerwire.EdgeRefusal
	if status != wantStatus || json.Unmarshal([]byte(body), &refusal) != nil || refusal.Reason != reason {
		t.Fatalf("%s: %d %s, want %d with the reason %s", what, status, strings.TrimSpace(body), wantStatus, reason)
	}
	if header.Get("Retry-After") == "" || header.Get("Retry-After") == "0" {
		t.Fatalf("%s: Retry-After %q, want the wait in whole seconds, at least 1", what, header.Get("Retry-After"))
	}
}

// TestEdgeAgentTokenBucketBoundsAnAdmittedToken holds the gate's bucket of each agent token
// (edgeTokenLimit) in front of Dispatch: a token Dispatch accepts is served its burst, each request
// asking Dispatch once, and once its bucket is spent its next request is refused 429
// agent_token_rate_limited with Retry-After, with Dispatch not asked and nothing forwarded, while
// another token, from the same address, is still served. The address's bucket is spent by none of
// it. Control: the burst before the refusal is served and forwarded, one ask each.
func TestEdgeAgentTokenBucketBoundsAnAdmittedToken(t *testing.T) {
	t.Parallel()
	var forwarded atomic.Int64
	front := newEdgeFront(t, answeringUpstream(&forwarded))
	busy := newEdgeAgentCredential(t, "ada", "tok-bucket-busy", "PBUCKET")
	other := newEdgeAgentCredential(t, "ada", "tok-bucket-other", "PBUCKET")
	front.dispatch.live(t, busy)
	front.dispatch.live(t, other)

	served := 0
	for range 2 * edgeTokenLimit.Burst {
		asked, before := front.dispatch.asked(busy), forwarded.Load()
		status, header, body, err := front.sessions(t, busy)
		if err != nil {
			t.Fatalf("request %d of token %s got no answer: %v", served+1, busy.id, err)
		}
		if status == http.StatusOK {
			if front.dispatch.asked(busy)-asked != 1 || forwarded.Load()-before != 1 {
				t.Fatalf("served request %d of token %s asked Dispatch %d times and was forwarded %d times, want once each",
					served+1, busy.id, front.dispatch.asked(busy)-asked, forwarded.Load()-before)
			}
			served++
			continue
		}
		requireEdgeGateRefusal(t, "the request of token "+busy.id+" past its bucket", status, header, body, http.StatusTooManyRequests, listenerwire.EdgeReasonAgentTokenRateLimited)
		if front.dispatch.asked(busy) != asked || forwarded.Load() != before {
			t.Fatalf("the request of token %s its bucket refused asked Dispatch %d times and was forwarded %d times, want neither",
				busy.id, front.dispatch.asked(busy)-asked, forwarded.Load()-before)
		}
		if strings.Contains(body, "PBUCKET") || strings.Contains(body, busy.token) {
			t.Fatalf("the refusal of a spent token's request names its project or its token: %s", body)
		}
		break
	}
	if served < edgeTokenLimit.Burst || served == 2*edgeTokenLimit.Burst {
		t.Fatalf("token %s was served %d requests before its first refusal, want its burst of %d and then a refusal", busy.id, served, edgeTokenLimit.Burst)
	}
	if status, _, body, err := front.sessions(t, other); err != nil || status != http.StatusOK {
		t.Fatalf("token %s's request from the same address once token %s spent its bucket: %d %s (%v), want 200: one token's requests spent another's", other.id, busy.id, status, body, err)
	}
}

// TestEdgeAgentTokenBucketsAreBoundedInMemory holds the bound on the token buckets the gate keeps
// (ratelimit.Bounded, edgeTokenBucketsKept): with room for two, a token Dispatch refuses leaves no
// bucket behind, so a second accepted token still gets one; and once two accepted tokens each hold
// what they spent, a third token's request is refused 503 agent_tokens_at_bound with Retry-After,
// logged, and with Dispatch not asked about it. The two kept tokens are still served.
func TestEdgeAgentTokenBucketsAreBoundedInMemory(t *testing.T) {
	t.Parallel()
	var forwarded atomic.Int64
	front := newEdgeFront(t, answeringUpstream(&forwarded))
	front.gate.spent = ratelimit.NewBounded(edgeTokenLimit, 2)
	first := newEdgeAgentCredential(t, "ada", "tok-kept-first", "PKEPT")
	refused := newEdgeAgentCredential(t, "ada", "tok-kept-refused", "PKEPT")
	second := newEdgeAgentCredential(t, "bea", "tok-kept-second", "PKEPT")
	third := newEdgeAgentCredential(t, "cy", "tok-kept-third", "PKEPT")
	for _, credential := range []edgeAgentCredential{first, second, third} {
		front.dispatch.live(t, credential)
	}

	if status, _, body, err := front.sessions(t, first); err != nil || status != http.StatusOK {
		t.Fatalf("token %s's first request: %d %s (%v), want 200", first.id, status, body, err)
	}
	if status, _, body, err := front.sessions(t, refused); err != nil || status != http.StatusUnauthorized {
		t.Fatalf("token %s, which Dispatch does not know: %d %s (%v), want 401", refused.id, status, body, err)
	}
	if status, _, body, err := front.sessions(t, second); err != nil || status != http.StatusOK {
		t.Fatalf("token %s's first request after a refused token's: %d %s (%v), want 200: the refused token kept its bucket", second.id, status, body, err)
	}
	status, header, body, err := front.sessions(t, third)
	if err != nil {
		t.Fatalf("token %s's request got no answer: %v", third.id, err)
	}
	requireEdgeGateRefusal(t, "token "+third.id+"'s request while two buckets are kept", status, header, body, http.StatusServiceUnavailable, listenerwire.EdgeReasonAgentTokensAtBound)
	if asked := front.dispatch.asked(third); asked != 0 {
		t.Fatalf("the gate asked Dispatch %d times about token %s, which it kept no bucket for, want none", asked, third.id)
	}
	if !strings.Contains(front.logs.String(), listenerwire.EdgeReasonAgentTokensAtBound) {
		t.Fatalf("the gate's log names no refusal %s:\n%s", listenerwire.EdgeReasonAgentTokensAtBound, front.logs.String())
	}
	for _, credential := range []edgeAgentCredential{first, second} {
		if status, _, body, err := front.sessions(t, credential); err != nil || status != http.StatusOK {
			t.Fatalf("kept token %s's request at the bound: %d %s (%v), want 200", credential.id, status, body, err)
		}
	}
}

// TestEdgeForwardAnswersAnUpstreamThatNeverAnswers503 holds the forward's wait inside the edge's
// own server's deadlines (edgeServerWait, edgeAnswerMargin): a shared listener that takes the
// request and never answers gets the client the 503 with Retry-After 1 that unreached writes,
// before the server's deadline, and not a connection the deadline cut.
func TestEdgeForwardAnswersAnUpstreamThatNeverAnswers503(t *testing.T) {
	t.Parallel()
	var taken atomic.Int64
	front := newEdgeFront(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		taken.Add(1)
		<-r.Context().Done()
	}))
	credential := newEdgeAgentCredential(t, "ada", "tok-never-answered", "PHUNG")
	front.dispatch.live(t, credential)

	sent := time.Now()
	status, header, body, err := front.sessions(t, credential)
	elapsed := time.Since(sent)
	if err != nil {
		t.Fatalf("GET /v1/sessions to a shared listener that never answers ended after %v with no answer: %v, want the 503 with Retry-After 1", elapsed.Round(time.Millisecond), err)
	}
	if status != http.StatusServiceUnavailable || header.Get("Retry-After") != "1" {
		t.Fatalf("GET /v1/sessions to a shared listener that never answers: %d (Retry-After %q) %s after %v, want 503 with Retry-After 1",
			status, header.Get("Retry-After"), strings.TrimSpace(body), elapsed.Round(time.Millisecond))
	}
	if taken.Load() != 1 {
		t.Fatalf("the shared listener took %d forwards, want the one", taken.Load())
	}
	if elapsed >= edgeServerWait {
		t.Fatalf("the 503 came %v after the request, past the edge server's %v deadline", elapsed.Round(time.Millisecond), edgeServerWait)
	}
}

// TestEdgeForwardFollowsNoRedirect holds that the edge sends the caller's agent token to the shared
// listener's address alone: a stand-in shared listener that answers each request with a redirect to
// another listener gets, from the forward, the client the 503 with Retry-After 1 and no Location,
// and, from the edge's check of a session, an error; the redirect's target receives no request.
// Control: the stand-in received each of them.
func TestEdgeForwardFollowsNoRedirect(t *testing.T) {
	t.Parallel()
	var reached atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Add(1)
		writeJSON(w, http.StatusOK, map[string]any{})
	}))
	t.Cleanup(target.Close)
	for _, redirect := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		var asked atomic.Int64
		front := newEdgeFront(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			asked.Add(1)
			http.Redirect(w, r, target.URL+r.URL.Path, redirect)
		}))
		credential := newEdgeAgentCredential(t, "ada", "tok-redirected", "PREDIRECT")
		front.dispatch.live(t, credential)

		status, header, body, err := front.sessions(t, credential)
		if err != nil || status != http.StatusServiceUnavailable || header.Get("Retry-After") != "1" || header.Get("Location") != "" {
			t.Errorf("GET /v1/sessions answered %d by the shared listener's address: %d (Retry-After %q, Location %q) %s (%v), want 503 with Retry-After 1 and no Location",
				redirect, status, header.Get("Retry-After"), header.Get("Location"), strings.TrimSpace(body), err)
		}
		ctx, cancel := context.WithTimeout(testwait.Context(t), edgeServerWait)
		_, err = front.forward.check(ctx, "ses_redirected", credential.token)
		cancel()
		if err == nil || !strings.Contains(err.Error(), "redirect") {
			t.Errorf("the edge check answered %d by the shared listener's address: error %v, want the redirect refused", redirect, err)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the edge check answered %d waited out its deadline, want the redirect refused at once", redirect)
		}
		if asked.Load() != 2 {
			t.Errorf("control: the shared listener's address received %d requests, want the forward and the check", asked.Load())
		}
	}
	if reached.Load() != 0 {
		t.Fatalf("the redirect's target received %d requests, want none: the edge followed a redirect with the caller's agent token", reached.Load())
	}
}

// silentNATSHub is a hub that takes each connection and never sends NATS's INFO, so a client's
// connect to it waits out the client's own timeout (edgeSessionConnWait for an edge session's). It
// answers its URL, the function that closes it and every connection it took, and the function that
// counts the connections it took.
func silentNATSHub(t *testing.T) (string, func(), func() int) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the silent hub: %v", err)
	}
	var mu sync.Mutex
	var taken []net.Conn
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			taken = append(taken, conn)
			mu.Unlock()
		}
	}()
	stop := func() {
		_ = listener.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range taken {
			_ = conn.Close()
		}
	}
	t.Cleanup(stop)
	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(taken)
	}
	return "nats://" + listener.Addr().String(), stop, count
}

// TestEdgeSocketOpenAnswersAHubThatNeverAnswers503 holds a relay socket's open inside the edge's
// own server's deadlines (edgeServerWait, edgeAnswerMargin): with Dispatch accepting the token and
// the shared listener accepting the session's edge check, a hub of three servers that each take the
// connection and never answer, a first connect of three times edgeSessionConnWait, gets the client
// the upgrade's 503 with Retry-After 1, before the server's deadline, and not a connection the
// deadline cut. The pair's next socket, opened while that connect still runs, joins it and dials no
// connect of its own: the three servers take one connection each in all.
func TestEdgeSocketOpenAnswersAHubThatNeverAnswers503(t *testing.T) {
	t.Parallel()
	dispatch := newEdgeAgentDispatch(t)
	upstream := newRelaySocketUpstream(t)
	upstreamURL, err := url.Parse(upstream.server.URL)
	if err != nil {
		t.Fatalf("parse the stand-in shared listener's URL: %v", err)
	}
	logs := &cmdtest.LockedBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the edge's log:\n%s", logs.String())
		}
	})
	logger := logging.NewWithWriter("edge-front", logs)
	var hubs []string
	var stops []func()
	var counts []func() int
	for range 3 {
		hub, stop, taken := silentNATSHub(t)
		hubs, stops, counts = append(hubs, hub), append(stops, stop), append(counts, taken)
	}
	tokens := agenttoken.New(agenttoken.Options{DispatchURL: dispatch.URL(), HTTPClient: &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}})
	forward := newEdgeForward(upstreamURL, relaySocketPlatformToken{}, logger)
	sockets := newRelaySockets(tokens, forward, newEdgeSessionConns(hubs, relaySocketPlatformToken{}, "edge-front", logger), logger)
	t.Cleanup(sockets.stop)
	// Ahead of the stop, which waits for the connect it opened: closed, the hubs end it at once.
	t.Cleanup(func() {
		for _, stop := range stops {
			stop()
		}
	})
	server := httptest.NewUnstartedServer(nil)
	server.Config = newEdgeServer(newEdgeGate(tokens, logger), forward, http.HandlerFunc(sockets.serve))
	server.Start()
	t.Cleanup(server.Close)
	credential := newEdgeAgentCredential(t, "ada", "tok-silent-hub", "PSILENT")
	dispatch.live(t, credential)

	dialer := websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: 30 * time.Second}
	sent := time.Now()
	ws, response, err := dialer.DialContext(testwait.Context(t), "ws"+strings.TrimPrefix(server.URL, "http")+relaySocketPath("ses_silent_hub"),
		upgradeHeader(credential))
	elapsed := time.Since(sent)
	if ws != nil {
		_ = ws.Close()
		t.Fatalf("the relay socket opened on a hub that never answered a connect, after %v", elapsed.Round(time.Millisecond))
	}
	if response == nil {
		t.Fatalf("the relay socket's upgrade on a hub that never answers ended after %v with no answer: %v, want the 503 with Retry-After 1", elapsed.Round(time.Millisecond), err)
	}
	if response.StatusCode != http.StatusServiceUnavailable || response.Header.Get("Retry-After") != "1" {
		t.Fatalf("the relay socket's upgrade on a hub that never answers: %s after %v, want 503 with Retry-After 1", describeUpgrade(response), elapsed.Round(time.Millisecond))
	}
	if elapsed >= edgeServerWait {
		t.Fatalf("the 503 came %v after the upgrade, past the edge server's %v deadline", elapsed.Round(time.Millisecond), edgeServerWait)
	}
	if !strings.Contains(logs.String(), "session connection did not open") {
		t.Fatalf("the edge's log names no session connection that did not open:\n%s", logs.String())
	}

	// The first connect still runs (three servers of edgeSessionConnWait each): the pair's next
	// socket waits for it and dials nothing of its own.
	again, response, err := dialer.DialContext(testwait.Context(t), "ws"+strings.TrimPrefix(server.URL, "http")+relaySocketPath("ses_silent_hub"),
		upgradeHeader(credential))
	if again != nil {
		_ = again.Close()
		t.Fatalf("the pair's second relay socket opened on a hub that never answered a connect")
	}
	if response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("the pair's second relay socket's upgrade: %v, %v, want 503", response, err)
	}
	taken := 0
	for _, count := range counts {
		taken += count()
	}
	if taken > len(hubs) {
		t.Errorf("the hub's servers took %d connections for one pair's two sockets, want at most %d: the second socket dialled a connect of its own beside the first's", taken, len(hubs))
	}
}
