// The recording proxy of the dispatch broker rig (dispatch_broker_live_test.go, built with
// `-tags e2e`, whose benchmarks scripts/e2e/dispatch-broker.sh runs as a tool), and the test of
// that proxy, which needs no rig: an httptest server in front of another, in one process, done in
// well under a second. It is untagged so the race legs of internal/daemon run that test, while the
// rig itself, which only the tool's benchmarks start, stays behind its tag.

package daemon

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// proxyRecord is one request through the proxy: when it came, at which of the proxy's two
// addresses, its method and route, its Authorization scheme, the digest of the token it presented,
// and the status and code Dispatch answered.
type proxyRecord struct {
	At      time.Time
	Address string
	Method  string
	Route   string
	Scheme  string
	Token   string
	Status  int
	Code    string
}

// recordingProxy is the proxy in front of Dispatch: it forwards each request as it came and keeps
// a record of it. The tokens themselves are kept apart, by digest, for the broker's
// introspection alone; no table prints one.
//
// A request's record takes its place when the request arrives, and its status and code only once
// the handler is done with Dispatch's answer, gone out whole or broken off, which can be after the
// client has read that answer and returned: the client stops reading at the body's last byte, while
// the handler is still writing.
// So a reader that marks the records, has a client write and then reads them (since) waits for
// every request it may have read in flight to land, rather than reading before its record does.
type recordingProxy struct {
	mu      sync.Mutex
	landed  *sync.Cond // signalled each time a request's record lands
	target  *url.URL
	records []proxyRecord
	// inFlight is the index in records of each request whose handler has not finished.
	inFlight map[int]struct{}
	tokens   map[string]string
	// arrived signals that a request's record has taken its place in records, its token's digest
	// already set. The handler sends without blocking, and the channel holds one signal, so
	// signals that come while one is unread fold into it: a reader reads every record from its
	// own index on (tokensFrom), whatever number of signals it took.
	arrived chan struct{}
}

// newRecordingProxy is a proxy with no record, pointed at no Dispatch yet (forward).
func newRecordingProxy() *recordingProxy {
	p := &recordingProxy{inFlight: map[int]struct{}{}, tokens: map[string]string{}, arrived: make(chan struct{}, 1)}
	p.landed = sync.NewCond(&p.mu)
	return p
}

// forward points the proxy at Dispatch.
func (p *recordingProxy) forward(base string) {
	target, err := url.Parse(base)
	if err != nil {
		panic(err)
	}
	p.mu.Lock()
	p.target = target
	p.mu.Unlock()
}

// at is the proxy's handler at the address it names.
func (p *recordingProxy) at(address string) http.Handler {
	forward := &httputil.ReverseProxy{
		Rewrite: func(out *httputil.ProxyRequest) {
			p.mu.Lock()
			target := p.target
			p.mu.Unlock()
			out.SetURL(target)
		},
		FlushInterval: -1,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		record := proxyRecord{At: time.Now(), Address: address, Method: request.Method, Route: request.URL.RequestURI()}
		record.Scheme, record.Token = p.credential(request.Header.Get("Authorization"))
		p.mu.Lock()
		ready := p.target != nil
		index := len(p.records)
		p.records = append(p.records, record)
		p.inFlight[index] = struct{}{}
		p.mu.Unlock()
		select {
		case p.arrived <- struct{}{}:
		default:
		}
		answer := &answerRecorder{ResponseWriter: w}
		// The record lands on every way out of this handler. ReverseProxy, under an HTTP server,
		// aborts the handler with panic(http.ErrAbortHandler) when an answer breaks off part way,
		// so a landing after ServeHTTP would never run and every since() from its mark would wait
		// for good. The deferred landing records what the proxy saw, and the panic goes on to the
		// server as before.
		defer func() {
			record.Status = answer.status
			if record.Status == 0 {
				record.Status = http.StatusOK
			}
			if record.Status/100 != 2 {
				var refusal struct {
					Code string `json:"code"`
				}
				if json.Unmarshal(answer.body.Bytes(), &refusal) == nil {
					record.Code = refusal.Code
				}
			}
			p.mu.Lock()
			p.records[index] = record
			delete(p.inFlight, index)
			p.landed.Broadcast()
			p.mu.Unlock()
		}()
		if ready {
			forward.ServeHTTP(answer, request)
		} else {
			http.Error(answer, "the rig's proxy has no Dispatch yet", http.StatusServiceUnavailable)
		}
	})
}

// credential is the scheme of an Authorization header and the digest of its token, keeping the
// token for introspection: "none" and no digest where the request carried no header.
func (p *recordingProxy) credential(header string) (string, string) {
	if header == "" {
		return "none", ""
	}
	scheme, token, _ := strings.Cut(header, " ")
	sum := sha256.Sum256([]byte(token))
	digest := hex.EncodeToString(sum[:])[:12]
	p.mu.Lock()
	p.tokens[digest] = token
	p.mu.Unlock()
	return scheme, digest
}

// count is how many requests have reached the proxy, those still in flight included.
func (p *recordingProxy) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.records)
}

// since is every request recorded after the first mark, once each of them has landed. A caller
// reads it after the writes it made returned, so each request of those writes has reached the
// proxy and taken its place; only its answer can still be going out, and that ends.
func (p *recordingProxy) since(mark int) []proxyRecord {
	p.mu.Lock()
	defer p.mu.Unlock()
	for p.inFlightFrom(mark) {
		p.landed.Wait()
	}
	return append([]proxyRecord(nil), p.records[mark:]...)
}

// inFlightFrom is whether a request recorded at mark or after it is still in flight. The caller
// holds p.mu.
func (p *recordingProxy) inFlightFrom(mark int) bool {
	for index := range p.inFlight {
		if index >= mark {
			return true
		}
	}
	return false
}

// answerRecorder is a ResponseWriter that keeps the status written and the first bytes of the
// body, where a refusal's code is.
type answerRecorder struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (a *answerRecorder) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
	a.ResponseWriter.WriteHeader(status)
}

func (a *answerRecorder) Write(b []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	if room := 8<<10 - a.body.Len(); room > 0 {
		a.body.Write(b[:min(len(b), room)])
	}
	return a.ResponseWriter.Write(b)
}

func (a *answerRecorder) Unwrap() http.ResponseWriter { return a.ResponseWriter }

// The rig's proxy lands the record of a request whose answer breaks off part way through its body.
// httputil.ReverseProxy, running under an HTTP server, aborts the handler with
// http.ErrAbortHandler when it cannot copy the whole body, so a record landed only after
// forward.ServeHTTP returns never lands, its request stays in flight, and since() waits for it
// until the test's own -timeout. Dispatch whose connection drops mid-answer, or a client that
// gives up while the answer is still going out, is that case. A table must name such a request
// with what the proxy saw of it, and since() must return once the client's call has.
func TestTheRigsProxyLandsARecordWhoseAnswerBreaksOff(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler) // the connection closes with 93 bytes of the body unsent
	}))
	t.Cleanup(upstream.Close)
	proxy := newRecordingProxy()
	proxy.forward(upstream.URL)
	front := httptest.NewServer(proxy.at("proxy"))
	t.Cleanup(front.Close)

	mark := proxy.count()
	answer, err := http.Get(front.URL + "/api/v1/whoami")
	if err == nil {
		_, _ = io.Copy(io.Discard, answer.Body)
		_ = answer.Body.Close()
	}
	read := make(chan []proxyRecord, 1)
	go func() { read <- proxy.since(mark) }()
	select {
	case records := <-read:
		if len(records) != 1 || records[0].Route != "/api/v1/whoami" {
			t.Fatalf("since(%d) = %+v, want the one request to /api/v1/whoami", mark, records)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("since(%d) still waits 10 s after the client's call returned: the record of a request whose answer broke off never lands, so every since() from that mark on waits until the test times out", mark)
	}
}
