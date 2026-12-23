// The seams the whole-daemon tests of a next change's own todo write hold the daemon at
// (next_change_write_scratch_dispatch_test.go), which newNextChangeWriteRig boots the done-by-checks
// rig with (doneByChecksOptions.tune and dispatchURL): the gate of the outbox's status rows
// (statusRowGate), the hold of an event the consumers deliver (consumedEventHold), the failure of a
// row's finish (finishFailure), and a proxy between the daemon's Dispatch client and the scratch
// Dispatch that answers one issue's marked status write as its test chooses (doneByChecksProxy).
package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testport"
)

type doneByChecksProxy struct {
	t         *testing.T
	url       string
	proxy     *httputil.ReverseProxy
	notServed []byte

	mu      sync.Mutex
	issue   string
	answer  markedReply
	release chan struct{}
	writes  []proxiedWrite
}

type markedReply int

const (
	markedForwarded markedReply = iota
	markedHeld
	markedDropped
	markedNotServed
	markedLostThenNotServed
)

type proxiedWrite struct {
	method, path     string
	status           string
	expectedSequence int64
	writeID          string
	did              string
	answered         int
}

const (
	proxyForwarded = "forwarded"
	proxyHeld      = "held, then forwarded"
	proxyDropped   = "forwarded, then the connection broken before the answer"
	proxyLost      = "the connection broken, not forwarded"
	proxyNotServed = "answered the router's 404, not forwarded"
)

// String is the write as the log shows it.
func (w proxiedWrite) String() string {
	text := fmt.Sprintf("%s %s status %s at expected_sequence %d", w.method, w.path, w.status, w.expectedSequence)
	if w.writeID != "" {
		text += " write_id " + w.writeID
	}
	text += ": " + w.did
	if w.answered != 0 {
		text += fmt.Sprintf(", Dispatch answered %d", w.answered)
	}
	return text
}

func newDoneByChecksProxy(t *testing.T, dispatchURL string) *doneByChecksProxy {
	t.Helper()
	target, err := url.Parse(dispatchURL)
	if err != nil {
		t.Fatalf("parse the scratch Dispatch's address %s: %v", dispatchURL, err)
	}
	notServed := routerNotFoundBody(t)
	p := &doneByChecksProxy{t: t, notServed: notServed, release: make(chan struct{}), proxy: &httputil.ReverseProxy{
		Rewrite: func(request *httputil.ProxyRequest) { request.SetURL(target) },
		ErrorHandler: func(w http.ResponseWriter, request *http.Request, err error) {
			t.Logf("dispatch proxy: %s %s reached no answer of Dispatch: %v", request.Method, request.URL.Path, err)
			w.WriteHeader(http.StatusBadGateway)
		},
	}}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the rig's proxy to Dispatch: %v", err)
	}
	server := httptest.NewUnstartedServer(p)
	_ = server.Listener.Close()
	server.Listener = listener
	server.Config.SetKeepAlivesEnabled(false)
	server.Start()
	t.Cleanup(server.Close)
	p.url = server.URL
	return p
}

func (p *doneByChecksProxy) watch(issue string, answer markedReply) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.issue, p.answer = issue, answer
}

func (p *doneByChecksProxy) writesOf() []proxiedWrite {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.writes)
}

func (p *doneByChecksProxy) releaseHeld() {
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case <-p.release:
	default:
		close(p.release)
	}
}

func (p *doneByChecksProxy) open() { p.releaseHeld() }

func (p *doneByChecksProxy) keep(write proxiedWrite) {
	p.mu.Lock()
	p.writes = append(p.writes, write)
	p.mu.Unlock()
	p.t.Logf("dispatch proxy: %s", write)
}

func (p *doneByChecksProxy) lostBefore() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.ContainsFunc(p.writes, func(write proxiedWrite) bool { return write.did == proxyLost })
}

func (p *doneByChecksProxy) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	p.mu.Lock()
	issue, answer, release := p.issue, p.answer, p.release
	p.mu.Unlock()
	marked := issue != "" && req.Method == http.MethodPost && req.URL.Path == "/api/v2/issues/"+issue+"/status-writes"
	patched := issue != "" && req.Method == http.MethodPatch && req.URL.Path == "/api/v1/issues/"+issue
	if !marked && !patched {
		p.proxy.ServeHTTP(w, req)
		return
	}
	body, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil {
		http.Error(w, "read the request", http.StatusBadRequest)
		return
	}
	req.Body, req.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	var members struct {
		Status           string `json:"status"`
		ExpectedSequence int64  `json:"expected_sequence"`
		WriteID          string `json:"write_id"`
	}
	_ = json.Unmarshal(body, &members)
	if patched && members.Status == "" {
		p.proxy.ServeHTTP(w, req)
		return
	}
	write := proxiedWrite{method: req.Method, path: req.URL.Path, status: members.Status, expectedSequence: members.ExpectedSequence,
		writeID: members.WriteID}
	if patched {
		answer = markedForwarded
	}
	switch {
	case answer == markedNotServed, answer == markedLostThenNotServed && p.lostBefore():
		write.did = proxyNotServed
		p.keep(write)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write(p.notServed)
		return
	case answer == markedLostThenNotServed:
		write.did = proxyLost
		p.keep(write)
		breakConnection(w)
		return
	}
	answered := httptest.NewRecorder()
	p.proxy.ServeHTTP(answered, req)
	write.answered = answered.Code
	switch answer {
	case markedHeld:
		write.did = proxyHeld
		p.keep(write)
		select {
		case <-release:
		case <-req.Context().Done():
		}
	case markedDropped:
		write.did = proxyDropped
		p.keep(write)
		breakConnection(w)
		return
	default:
		write.did = proxyForwarded
		p.keep(write)
	}
	result := answered.Result()
	for name, values := range result.Header {
		w.Header()[name] = values
	}
	w.WriteHeader(result.StatusCode)
	_, _ = io.Copy(w, result.Body)
}

func breakConnection(w http.ResponseWriter) {
	if hijacker, ok := w.(http.Hijacker); ok {
		if conn, _, err := hijacker.Hijack(); err == nil {
			_ = conn.Close()
			return
		}
	}
	panic(http.ErrAbortHandler)
}

type statusRowGate struct {
	mu     sync.Mutex
	held   map[statusRowKey]*heldStatusRow
	opened chan struct{}
	once   sync.Once
}

type statusRowKey struct {
	issue string
	kind  record.StatusRowKind
}

type heldStatusRow struct {
	what  string
	runs  chan record.OutboxRow
	pass  chan struct{}
	freed chan struct{}
	once  sync.Once
}

func newStatusRowGate() *statusRowGate {
	return &statusRowGate{held: map[statusRowKey]*heldStatusRow{}, opened: make(chan struct{})}
}

func (g *statusRowGate) hold(issue string, kind record.StatusRowKind) *heldStatusRow {
	h := &heldStatusRow{what: fmt.Sprintf("%s's %s status row", issue, kind), runs: make(chan record.OutboxRow, 16),
		pass: make(chan struct{}, 16), freed: make(chan struct{})}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.held[statusRowKey{issue: issue, kind: kind}] = h
	return h
}

func (g *statusRowGate) before(row record.OutboxRow) {
	write, ok := statusWriteOf(row)
	if !ok {
		return
	}
	g.mu.Lock()
	h := g.held[statusRowKey{issue: row.Issue, kind: write.Kind}]
	g.mu.Unlock()
	if h == nil {
		return
	}
	select {
	case h.runs <- row:
	case <-h.freed:
		return
	case <-g.opened:
		return
	}
	select {
	case <-h.pass:
	case <-h.freed:
	case <-g.opened:
	}
}

func (g *statusRowGate) open() { g.once.Do(func() { close(g.opened) }) }

func (h *heldStatusRow) reached(t *testing.T, what string) record.OutboxRow {
	t.Helper()
	select {
	case row := <-h.runs:
		t.Logf("the run of %s (outbox row %d, %d attempts before it) waits at the gate before it reads Dispatch: %s", h.what, row.ID, row.Attempts, what)
		return row
	case <-time.After(stepRecordsWait):
		t.Fatalf("no run of %s reached the gate within %s: %s", h.what, stepRecordsWait, what)
		return record.OutboxRow{}
	}
}

func (h *heldStatusRow) letThrough() { h.pass <- struct{}{} }

func (h *heldStatusRow) free() { h.once.Do(func() { close(h.freed) }) }

type consumedEventHold struct {
	mu      sync.Mutex
	issue   string
	reached chan intake.DispatchIssue
	release chan struct{}
	opened  chan struct{}
	once    sync.Once
}

func newConsumedEventHold() *consumedEventHold {
	return &consumedEventHold{opened: make(chan struct{})}
}

func (h *consumedEventHold) hold(issue string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.issue, h.reached, h.release = issue, make(chan intake.DispatchIssue, 1), make(chan struct{})
}

func (h *consumedEventHold) drops(fact intake.Fact) bool {
	event, ok := fact.(intake.DispatchIssue)
	if !ok || event.WriteID == "" {
		return false
	}
	h.mu.Lock()
	armed := h.issue != "" && event.Key == h.issue
	reached, release := h.reached, h.release
	if armed {
		h.issue = ""
	}
	h.mu.Unlock()
	if !armed {
		return false
	}
	reached <- event
	select {
	case <-release:
	case <-h.opened:
	}
	return false
}

func (h *consumedEventHold) held(t *testing.T) intake.DispatchIssue {
	t.Helper()
	h.mu.Lock()
	reached := h.reached
	h.mu.Unlock()
	select {
	case event := <-reached:
		t.Logf("the consumers' delivery of %s's event at sequence %d (status %s, write_id %s) waits inside its transaction, before the workflow's handlers",
			event.Key, event.Seq, event.Status, event.WriteID)
		return event
	case <-time.After(stepRecordsWait):
		t.Fatalf("no event of a marked status write reached the consumers' hold within %s", stepRecordsWait)
		return intake.DispatchIssue{}
	}
}

func (h *consumedEventHold) letThrough() {
	h.mu.Lock()
	defer h.mu.Unlock()
	select {
	case <-h.release:
	default:
		close(h.release)
	}
}

func (h *consumedEventHold) open() { h.once.Do(func() { close(h.opened) }) }

type finishFailure struct {
	mu     sync.Mutex
	row    int64
	failed int
}

func (f *finishFailure) failOnce(row int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.row = row
}

func (f *finishFailure) fails(row record.OutboxRow) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.row == 0 || row.ID != f.row || f.failed > 0 {
		return nil
	}
	f.failed++
	return errors.New("the test fails this finish once (overrides.failOutboxFinish)")
}

func (f *finishFailure) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.failed
}
