//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type w1APIAction string

const (
	w1APIForward    w1APIAction = "forward"
	w1APIRefuse     w1APIAction = "refuse"
	w1APIHold       w1APIAction = "hold"
	w1APIDropAnswer w1APIAction = "drop-answer"
	w1APIRequest                = "request"
	w1APIUpstream               = "upstream"
	w1WitnessPod                = "witness"
)

type w1APIExchange struct {
	ID             int         `json:"id"`
	Pod            string      `json:"pod"`
	Claim          claim.Token `json:"claim,omitempty"`
	Session        string      `json:"session,omitempty"`
	Generation     uint64      `json:"generation,omitempty"`
	Method         string      `json:"method"`
	Route          string      `json:"route"`
	Action         w1APIAction `json:"action"`
	RequestedAt    time.Time   `json:"requested_at"`
	ForwardedAt    time.Time   `json:"forwarded_at,omitzero"`
	UpstreamAt     time.Time   `json:"upstream_at,omitzero"`
	UpstreamStatus int         `json:"upstream_status,omitempty"`
	AnswerAt       time.Time   `json:"answer_at,omitzero"`
	Answer         string      `json:"answer"`
	LeasePresent   bool        `json:"lease_present"`
	Lease          bool        `json:"lease"`
}

type w1APIRule struct {
	action  w1APIAction
	release chan struct{}
}

type w1APIGate struct {
	pod, route, stage string
	claim             claim.Token
	action            w1APIAction
	reached           chan w1APIExchange
	release           chan struct{}
	once              sync.Once
}

func (g *w1APIGate) resume() { g.once.Do(func() { close(g.release) }) }

func (g *w1APIGate) await(t *testing.T) w1APIExchange {
	t.Helper()
	select {
	case exchange := <-g.reached:
		return exchange
	case <-time.After(paneReady):
		t.Fatalf("the daemon API proxy saw no %s boundary for pod %s route %s", g.stage, g.pod, g.route)
		return w1APIExchange{}
	}
}

type w1ContactProxy struct {
	base, upstream string
	resolve        func(string) (claim.Token, uint64, bool)
	server         *httptest.Server
	transport      *http.Transport
	closed         chan struct{}
	cancel         context.CancelFunc
	once           sync.Once

	mu        sync.Mutex
	rules     map[string]*w1APIRule
	gates     []*w1APIGate
	exchanges []w1APIExchange
	file      *os.File
	encoder   *json.Encoder
	writeErr  error
}

func newW1ContactProxy(t *testing.T, upstream, evidence string) *w1ContactProxy {
	t.Helper()
	file, err := os.OpenFile(filepath.Join(evidence, "daemon-api.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	p := &w1ContactProxy{
		upstream: upstream, transport: &http.Transport{}, closed: make(chan struct{}),
		rules: map[string]*w1APIRule{}, file: file, encoder: json.NewEncoder(file),
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	server := httptest.NewUnstartedServer(p)
	_ = server.Listener.Close()
	server.Listener = listener
	server.Config.BaseContext = func(net.Listener) context.Context { return ctx }
	server.Start()
	p.server, p.base = server, server.URL
	t.Cleanup(func() {
		p.close()
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.writeErr != nil {
			t.Errorf("persist daemon API exchanges: %v", p.writeErr)
		}
	})
	return p
}

func (p *w1ContactProxy) workerURL(pod string) string {
	return p.base + "/pod/" + url.PathEscape(pod)
}

func (p *w1ContactProxy) witnessURL() string { return p.workerURL(w1WitnessPod) }

func w1APIKey(pod, route string) string { return pod + "\n" + route }

func (p *w1ContactProxy) set(pod, route string, action w1APIAction) {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := w1APIKey(pod, route)
	if previous := p.rules[key]; previous != nil && previous.release != nil {
		close(previous.release)
	}
	rule := &w1APIRule{action: action}
	if action == w1APIHold {
		rule.release = make(chan struct{})
	}
	p.rules[key] = rule
}

func (p *w1ContactProxy) arm(pod, route, stage string, action w1APIAction) *w1APIGate {
	return p.armClaim("", pod, route, stage, action)
}

func (p *w1ContactProxy) armClaim(token claim.Token, pod, route, stage string, action w1APIAction) *w1APIGate {
	gate := &w1APIGate{pod: pod, route: route, stage: stage, action: action,
		claim: token, reached: make(chan w1APIExchange, 1), release: make(chan struct{})}
	p.mu.Lock()
	p.gates = append(p.gates, gate)
	p.mu.Unlock()
	return gate
}

func (p *w1ContactProxy) records() []w1APIExchange {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.exchanges)
}

func (p *w1ContactProxy) record(id int, change func(*w1APIExchange)) w1APIExchange {
	p.mu.Lock()
	defer p.mu.Unlock()
	change(&p.exchanges[id-1])
	exchange := p.exchanges[id-1]
	if p.writeErr == nil {
		p.writeErr = p.encoder.Encode(exchange)
		if p.writeErr == nil {
			p.writeErr = p.file.Sync()
		}
	}
	return exchange
}

func (p *w1ContactProxy) boundary(ctx context.Context, id int, stage string) (w1APIAction, bool) {
	p.mu.Lock()
	exchange := p.exchanges[id-1]
	var gate *w1APIGate
	for i, candidate := range p.gates {
		if candidate.stage == stage && (candidate.claim == "" || candidate.claim == exchange.Claim) &&
			(candidate.pod == exchange.Pod || candidate.pod == "*") && (candidate.route == exchange.Route || candidate.route == "*") {
			gate = candidate
			p.gates = slices.Delete(p.gates, i, i+1)
			break
		}
	}
	p.mu.Unlock()
	if gate == nil {
		return exchange.Action, true
	}
	exchange = p.record(id, func(record *w1APIExchange) {
		record.Action, record.Answer = gate.action, "barrier-"+stage
	})
	gate.reached <- exchange
	select {
	case <-gate.release:
		return gate.action, true
	case <-ctx.Done():
	case <-p.closed:
	}
	p.record(id, func(record *w1APIExchange) { record.Answer, record.AnswerAt = "cancelled", time.Now() })
	return gate.action, false
}

func (p *w1ContactProxy) rule(pod, route string) *w1APIRule {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, key := range []string{w1APIKey(pod, route), w1APIKey(pod, "*"), w1APIKey("*", route), w1APIKey("*", "*")} {
		if rule := p.rules[key]; rule != nil {
			return rule
		}
	}
	return &w1APIRule{action: w1APIForward}
}

func (p *w1ContactProxy) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	path, ok := strings.CutPrefix(req.URL.Path, "/pod/")
	pod, route, routed := strings.Cut(path, "/")
	if !ok || !routed || pod == "" {
		http.Error(w, "a simulated pod endpoint is required", http.StatusNotFound)
		return
	}
	route = "/" + route
	body, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil {
		return
	}
	var identity struct {
		Claim      claim.Token `json:"claimToken"`
		Session    string      `json:"sessionId"`
		Generation uint64      `json:"generation"`
		BootToken  string      `json:"bootToken"`
		Lease      *bool       `json:"lease"`
	}
	_ = json.Unmarshal(body, &identity)
	if identity.BootToken != "" && p.resolve != nil {
		if token, generation, known := p.resolve(identity.BootToken); known {
			identity.Claim, identity.Generation = token, generation
		}
	}
	rule := p.rule(pod, route)
	p.mu.Lock()
	id := len(p.exchanges) + 1
	p.exchanges = append(p.exchanges, w1APIExchange{
		ID: id, Pod: pod, Claim: identity.Claim, Session: identity.Session, Generation: identity.Generation,
		Method: req.Method, Route: route, RequestedAt: time.Now(), Action: rule.action, Answer: "pending",
		LeasePresent: identity.Lease != nil, Lease: identity.Lease != nil && *identity.Lease,
	})
	p.mu.Unlock()
	p.record(id, func(*w1APIExchange) {})
	action, proceed := p.boundary(req.Context(), id, w1APIRequest)
	if !proceed {
		w1AbortAnswer(w)
		return
	}
	if action == w1APIHold && rule.release != nil {
		p.record(id, func(record *w1APIExchange) { record.Answer = "held-unapplied" })
		select {
		case <-rule.release:
		case <-req.Context().Done():
			p.record(id, func(record *w1APIExchange) { record.Answer, record.AnswerAt = "cancelled", time.Now() })
			w1AbortAnswer(w)
			return
		case <-p.closed:
			p.record(id, func(record *w1APIExchange) { record.Answer, record.AnswerAt = "cancelled", time.Now() })
			w1AbortAnswer(w)
			return
		}
	}
	if action == w1APIRefuse {
		p.record(id, func(record *w1APIExchange) { record.Answer, record.AnswerAt = "closed-unapplied", time.Now() })
		w1AbortAnswer(w)
		return
	}
	upstream, err := http.NewRequestWithContext(req.Context(), req.Method, p.upstream+route, bytes.NewReader(body))
	if err != nil {
		panic(err)
	}
	upstream.URL.RawQuery = req.URL.RawQuery
	upstream.Header = req.Header.Clone()
	upstream.Header.Del("Connection")
	p.record(id, func(record *w1APIExchange) { record.ForwardedAt = time.Now() })
	response, err := p.transport.RoundTrip(upstream)
	if err != nil {
		p.record(id, func(record *w1APIExchange) { record.Answer, record.AnswerAt = "upstream-error", time.Now() })
		w1AbortAnswer(w)
		return
	}
	defer response.Body.Close()
	p.record(id, func(record *w1APIExchange) {
		record.UpstreamAt, record.UpstreamStatus = time.Now(), response.StatusCode
	})
	action, proceed = p.boundary(req.Context(), id, w1APIUpstream)
	if !proceed {
		w1AbortAnswer(w)
		return
	}
	if action == w1APIDropAnswer {
		_, _ = io.Copy(io.Discard, response.Body)
		p.record(id, func(record *w1APIExchange) { record.Answer, record.AnswerAt = "dropped-after-upstream", time.Now() })
		w1AbortAnswer(w)
		return
	}
	for name, values := range response.Header {
		if strings.EqualFold(name, "Connection") || strings.EqualFold(name, "Transfer-Encoding") {
			continue
		}
		w.Header()[name] = slices.Clone(values)
	}
	w.WriteHeader(response.StatusCode)
	_, err = io.Copy(w, response.Body)
	if err == nil {
		err = http.NewResponseController(w).Flush()
	}
	p.record(id, func(record *w1APIExchange) {
		record.Answer, record.AnswerAt = "written", time.Now()
		if err != nil {
			record.Answer = "write-failed"
		}
	})
}

func w1AbortAnswer(w http.ResponseWriter) {
	// A route is known only after accept; this is a closed HTTP connection, not ECONNREFUSED.
	if hijacker, ok := w.(http.Hijacker); ok {
		if conn, _, err := hijacker.Hijack(); err == nil {
			_ = conn.Close()
			return
		}
	}
	panic(http.ErrAbortHandler)
}

func (p *w1ContactProxy) close() {
	p.once.Do(func() {
		close(p.closed)
		p.cancel()
		p.server.CloseClientConnections()
		p.server.Close()
		p.transport.CloseIdleConnections()
		p.mu.Lock()
		defer p.mu.Unlock()
		if err := p.file.Close(); p.writeErr == nil {
			p.writeErr = err
		}
	})
}

func TestR1ContactProxyCloseCancelsOwnedRequests(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"request", "hold", "upstream", "headers", "body"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			reached := make(chan struct{})
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if stage != "headers" && stage != "body" {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				if stage == "body" {
					w.Header().Set("Content-Length", "1")
					w.WriteHeader(http.StatusOK)
					_ = http.NewResponseController(w).Flush()
				}
				close(reached)
				<-req.Context().Done()
			}))
			t.Cleanup(upstream.Close)
			proxy := newW1ContactProxy(t, upstream.URL, t.TempDir())
			var gate *w1APIGate
			switch stage {
			case "request":
				gate = proxy.arm("worker", "/healthz", w1APIRequest, w1APIForward)
			case "hold":
				proxy.set("worker", "/healthz", w1APIHold)
				gate = proxy.arm("worker", "/healthz", w1APIRequest, w1APIHold)
			case "upstream":
				gate = proxy.arm("worker", "/healthz", w1APIUpstream, w1APIForward)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, proxy.workerURL("worker")+"/healthz", nil)
			if err != nil {
				t.Fatal(err)
			}
			transport := &http.Transport{}
			defer transport.CloseIdleConnections()
			answer := make(chan error, 1)
			go func() {
				response, err := (&http.Client{Transport: transport}).Do(request)
				if err == nil {
					_, err = io.Copy(io.Discard, response.Body)
					_ = response.Body.Close()
				}
				answer <- err
			}()
			if gate != nil {
				testwait.Receive(t, "the proxy reaches its "+stage+" gate", gate.reached)
				if stage == "hold" {
					gate.resume()
					testwait.Eventually(t, "the proxy holds the request unapplied", func() bool {
						records := proxy.records()
						return len(records) == 1 && records[0].Answer == "held-unapplied"
					})
				}
			} else {
				testwait.Receive(t, "the upstream holds its "+stage, reached)
				if stage == "body" {
					testwait.Eventually(t, "the proxy receives the held upstream body", func() bool {
						records := proxy.records()
						return len(records) == 1 && records[0].UpstreamStatus == http.StatusOK
					})
				}
			}
			closed := make(chan struct{})
			go func() {
				proxy.close()
				close(closed)
			}()
			testwait.ReceiveWithin(t, 5*time.Second, "the daemon API proxy closes",
				"shutdown must cancel requests owned by the proxy rather than wait for their clients", closed)
			if err := testwait.Receive(t, "the cancelled proxy request ends", answer); err == nil {
				t.Fatal("proxy shutdown returned a successful response to a held request")
			}
		})
	}
}
