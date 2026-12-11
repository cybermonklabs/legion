package daemon

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type bootHeldDiagnosticSink struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	calls   atomic.Int64
	mu      sync.Mutex
	output  bytes.Buffer
}

func (w *bootHeldDiagnosticSink) Write(data []byte) (int, error) {
	w.calls.Add(1)
	w.once.Do(func() { close(w.entered) })
	<-w.release
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.output.Write(data)
}

func TestBootDiagnosticsHeldSinkDoesNotBlockTLSOrCapture(t *testing.T) {
	t.Parallel()
	sink := &bootHeldDiagnosticSink{entered: make(chan struct{}), release: make(chan struct{})}
	var release sync.Once
	defer release.Do(func() { close(sink.release) })
	heldWrite := make(chan struct{})
	go func() {
		_, _ = sink.Write(nil)
		close(heldWrite)
	}()
	testwait.Receive(t, "a writer to block in the diagnostic sink", sink.entered)
	d := newBootDiagnostics(sink, "candidate", "all")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	guard := bootTestOriginGuard(t, d)
	dialer := &bootSidecarDialer{origin: guard.front.Addr().String(),
		sidecars: []string{server.Listener.Addr().String()}, diagnostics: d}
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	transport := &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		DialContext: dialer.DialContext, DisableKeepAlives: true, TLSHandshakeTimeout: 5 * time.Second}
	defer transport.CloseIdleConnections()
	d.registerTransport(transport)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, bootDiagnosticCallKey{}, bootDiagnosticCall{requestID: 7, caller: "fixture"})
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+dialer.origin, nil)
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		response, err := (&http.Client{Transport: transport}).Do(request)
		if err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			if response.StatusCode != http.StatusOK {
				err = errors.New("the healthy TLS server did not answer HTTP 200")
			}
		}
		result <- err
	}()
	if err := testwait.Receive(t, "the healthy TLS call's result", result); err != nil {
		t.Fatalf("the healthy TLS call did not answer HTTP 200 within its 5 s request deadline beside the held diagnostic sink: %v", err)
	}
	if sink.calls.Load() != 1 {
		t.Fatal("a network callback invoked the diagnostic sink")
	}
	if !d.waitConnections(testwait.Context(t)) || !guard.closeAndWait(testwait.Context(t)) {
		t.Fatal("the healthy call or origin guard did not drain")
	}
	finished := make(chan bootDiagnosticIntegrity, 1)
	go func() { finished <- d.finish(false) }()
	testwait.Eventually(t, "the final flush to reach the held sink", func() bool { return sink.calls.Load() == 2 })
	captured := make(chan struct{})
	go func() {
		d.record(bootDiagnostic{Component: "transport", Operation: "round-trip"}, context.DeadlineExceeded)
		close(captured)
	}()
	testwait.Receive(t, "a post-seal capture to return while the sink is held", captured)
	release.Do(func() { close(sink.release) })
	account := testwait.Receive(t, "the final flush to end once the sink is released", finished)
	testwait.Receive(t, "the initial held writer to return", heldWrite)
	if account.LostLines != 1 || account.LateLines != 1 || account.LostBytes == 0 || account.complete() {
		t.Fatalf("post-seal loss was not accounted: %+v", account)
	}
	var mapping bootDiagnostic
	for _, event := range bootReadDiagnostics(t, sink.output.Bytes()) {
		if event.Operation == "dial-connected" {
			mapping = event
		}
	}
	if mapping.RequestID != 7 || mapping.LocalTCPPort == 0 || mapping.Operation != "dial-connected" ||
		mapping.Sidecar == nil || *mapping.Sidecar != 0 || mapping.ConnectionID != 1 {
		t.Fatalf("the healthy call lost its mapping: %+v", mapping)
	}
}

func TestBootDiagnosticsConcurrentCapturePersistsEachRecordOnce(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	d := newBootDiagnostics(&output, "candidate", "all")
	d.integrity.BudgetBytes = 4 * bootDiagnosticChunkBytes
	start := time.Now()
	d.begin(start)
	const workers, records = 8, 512
	var calls sync.WaitGroup
	for worker := range workers {
		calls.Add(1)
		go func() {
			defer calls.Done()
			for n := range records {
				d.record(bootDiagnostic{Component: "transport", Operation: "dial-connected", RequestID: int64(worker*records + n + 1),
					Process: strings.Repeat("x", 256)}, nil)
			}
		}()
	}
	calls.Wait()
	if output.Len() != 0 {
		t.Fatal("capture wrote to the sink")
	}
	beforeFlush := time.Now()
	d.setPhase("cleanup")
	account := d.finish(true)
	if !account.complete() || account.KeptLines != workers*records || account.KeptBytes <= bootDiagnosticChunkBytes ||
		account.FlushedBytes != int64(output.Len()) {
		t.Fatalf("incomplete concurrent capture: %+v", account)
	}
	seen := make(map[int64]bool, workers*records)
	decoder := json.NewDecoder(&output)
	for {
		var event bootDiagnostic
		if err := decoder.Decode(&event); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if event.RequestID < 1 || event.RequestID > workers*records || seen[event.RequestID] {
			t.Fatalf("invalid or duplicate retained ID: %d", event.RequestID)
		}
		seen[event.RequestID] = true
		if event.Phase != "t+0s" || event.Time.Before(start) || event.Time.After(beforeFlush) || event.Seconds == nil {
			t.Fatalf("persistence changed capture time or phase: %+v", event)
		}
	}
	if len(seen) != workers*records {
		t.Fatalf("retained %d unique records, want %d", len(seen), workers*records)
	}
}

func TestBootDiagnosticsCountsCapacityOversizeAndEncodingLoss(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	d := newBootDiagnostics(&output, "candidate", "all")
	event := d.event(bootDiagnostic{Component: "transport", Operation: "round-trip"}, io.EOF)
	line, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	d.integrity.BudgetBytes = int64(len(line) + 1)
	d.capture(event)
	d.capture(event)
	oversize := event
	oversize.Process = strings.Repeat("x", bootDiagnosticChunkBytes)
	oversizeLine, err := json.Marshal(oversize)
	if err != nil {
		t.Fatal(err)
	}
	d.capture(oversize)
	unencodable := event
	unencodable.Time = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	d.capture(unencodable)
	if output.Len() != 0 {
		t.Fatal("a loss path wrote to the sink")
	}
	account := d.finish(true)
	if account.KeptLines != 1 || account.FlushedLines != 1 || account.Unwritten != 0 || account.LostLines != 3 ||
		account.Unencodable != 1 || account.LostBytes != int64(len(line)+len(oversizeLine)+2) || account.complete() {
		t.Fatalf("loss accounting = %+v", account)
	}
	if !bytes.Equal(output.Bytes(), append(line, '\n')) {
		t.Fatal("loss changed the retained record")
	}
}

type bootPartialDiagnosticSink struct {
	written int
	err     error
}

func (w bootPartialDiagnosticSink) Write(data []byte) (int, error) {
	return min(w.written, len(data)), w.err
}

func TestBootDiagnosticsCountsFlushFailures(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		full bool
		err  error
	}{
		{name: "short write without error"},
		{name: "partial write with error", err: io.ErrClosedPipe},
		{name: "full write with error", full: true, err: io.ErrClosedPipe},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d := newBootDiagnostics(io.Discard, "candidate", "all")
			event := d.event(bootDiagnostic{Component: "transport", Operation: "round-trip"}, io.EOF)
			line, err := json.Marshal(event)
			if err != nil {
				t.Fatal(err)
			}
			d.capture(event)
			d.capture(event)
			written, lines := len(line)+6, int64(1)
			if row.full {
				written, lines = 2*(len(line)+1), 2
			}
			d.writer = bootPartialDiagnosticSink{written: written, err: row.err}
			account := d.finish(true)
			if account.WriteErrors != 1 || account.FlushedLines != lines || account.Unwritten != 2-lines ||
				account.FlushedBytes != int64(written) || account.LostLines != 0 || account.complete() {
				t.Fatalf("flush failure accounting = %+v", account)
			}
		})
	}
}

func TestBootDiagnosticsHeldSinkDoesNotBlockOriginGuardShutdown(t *testing.T) {
	t.Parallel()
	sink := &bootHeldDiagnosticSink{entered: make(chan struct{}), release: make(chan struct{})}
	var release sync.Once
	defer release.Do(func() { close(sink.release) })
	heldWrite := make(chan struct{})
	go func() {
		_, _ = sink.Write(nil)
		close(heldWrite)
	}()
	testwait.Receive(t, "a writer to block in the diagnostic sink", sink.entered)
	d := newBootDiagnostics(sink, "candidate", "all")
	guard := bootTestOriginGuard(t, d)
	client, err := net.Dial("tcp4", guard.front.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
	defer cancel()
	if deadline, bounded := ctx.Deadline(); bounded {
		if err := client.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	port := bootTCPPort(client.LocalAddr())
	if _, err := io.Copy(io.Discard, client); err != nil {
		t.Fatal(err)
	}
	if !guard.closeAndWait(ctx) {
		t.Fatal("origin guard shutdown waited on the held diagnostic sink")
	}
	testwait.Receive(t, "the origin guard to join its accept loop", guard.drained)
	if sink.calls.Load() != 1 {
		t.Fatal("an origin guard callback invoked the held diagnostic sink")
	}
	finished := make(chan bootDiagnosticIntegrity, 1)
	go func() { finished <- d.finish(true) }()
	testwait.Eventually(t, "the guard's final flush to reach the held sink", func() bool { return sink.calls.Load() == 2 })
	if !guard.closeAndWait(ctx) {
		t.Fatal("a repeated origin guard shutdown waited on diagnostic I/O")
	}
	release.Do(func() { close(sink.release) })
	account := testwait.Receive(t, "the guard's final flush", finished)
	testwait.Receive(t, "the initial held writer to return", heldWrite)
	if account.complete() || account.Bypassed != 1 || account.DrainErrors != 0 || account.LostLines != 0 {
		t.Fatalf("the origin bypass was not accounted: %+v", account)
	}
	events := bootReadDiagnostics(t, sink.output.Bytes())
	if len(events) != 2 || events[0].Component != "origin-guard" || events[0].Operation != "bypass" ||
		events[0].Side != "harness" || events[0].Direction != "caller-to-origin" || events[0].RemoteTCPPort != port ||
		events[1].Operation != "accept" || !events[1].Intentional {
		t.Fatalf("missing origin guard captures: %+v", events)
	}
}

func TestBootDiagnosticsOriginGuardWithoutBypassIsComplete(t *testing.T) {
	t.Parallel()
	d := newBootDiagnostics(io.Discard, "candidate", "all")
	guard := bootTestOriginGuard(t, d)
	if !guard.closeAndWait(testwait.Context(t)) {
		t.Fatal("the unused origin guard did not drain")
	}
	if account := d.finish(true); !account.complete() || account.Bypassed != 0 {
		t.Fatalf("unused origin guard accounting = %+v", account)
	}
}

func TestBootDiagnosticsFinalAccountFollowsTheClose(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	d := newBootDiagnostics(&output, "candidate", "all")
	d.record(bootDiagnostic{Component: "transport", Operation: "round-trip"}, io.EOF)
	if early := d.finish(true); !early.complete() {
		t.Fatalf("the flush lost evidence: %+v", early)
	}
	// The account finish returns is taken before the sink closes. A capture after the flush, a
	// failed close, a dial still active and an open connection reach only the final account.
	d.record(bootDiagnostic{Component: "transport", Operation: "round-trip"}, io.EOF)
	d.mu.Lock()
	d.activeDials = 1
	d.openConns = 1
	d.mu.Unlock()
	account := d.finalAccount(io.ErrClosedPipe)
	if account.complete() || account.LateLines != 1 || account.LostLines != 1 || account.WriteErrors != 1 ||
		account.ActiveDials != 1 || account.OpenConns != 1 {
		t.Fatalf("the final account missed what followed the flush: %+v", account)
	}
	clean := newBootDiagnostics(&bytes.Buffer{}, "candidate", "all")
	clean.record(bootDiagnostic{Component: "transport", Operation: "round-trip"}, io.EOF)
	clean.finish(true)
	if account := clean.finalAccount(nil); !account.complete() {
		t.Fatalf("a clean close made the final account incomplete: %+v", account)
	}
}

func TestBootDiagnosticsWaitConnectionsCountsADialThatDoesNotEnd(t *testing.T) {
	t.Parallel()
	d := newBootDiagnostics(io.Discard, "candidate", "all")
	if !d.waitConnections(testwait.Context(t)) {
		t.Fatal("waitConnections failed with no dial or connection active")
	}
	d.mu.Lock()
	d.activeDials = 1
	d.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if d.waitConnections(ctx) {
		t.Fatal("waitConnections reported a dial that never ended as stopped")
	}
	if account := d.finalAccount(nil); account.DrainErrors != 1 || account.ActiveDials != 1 || account.OpenConns != 0 || account.complete() {
		t.Fatalf("the unfinished dial was not accounted: %+v", account)
	}
}

func TestBootDiagnosticsWaitConnectionsOwnsAnOpenConnection(t *testing.T) {
	t.Parallel()
	d := newBootDiagnostics(io.Discard, "candidate", "all")
	front, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer front.Close()
	dialer := &bootSidecarDialer{origin: front.Addr().String(), sidecars: []string{front.Addr().String()}, diagnostics: d}
	connection, err := dialer.DialContext(testwait.Context(t), "tcp4", dialer.origin)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	peer, err := front.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	if account := d.finalAccount(nil); account.ActiveDials != 0 || account.OpenConns != 1 {
		t.Fatalf("the open TCP connection was not owned: %+v", account)
	}
	waited := make(chan bool, 1)
	go func() { waited <- d.waitConnections(testwait.Context(t)) }()
	testwait.Eventually(t, "the connection waiter to subscribe", func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.connectionChanged != nil
	})
	select {
	case <-waited:
		t.Fatal("an open connection let the wait return")
	default:
	}
	if account := d.finish(true); account.OpenConns != 1 || account.complete() {
		t.Fatalf("finish did not account for the open connection: %+v", account)
	}
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
	if !testwait.Receive(t, "the closed connection to release its waiter", waited) {
		t.Fatal("a closed connection kept the wait active")
	}
	if account := d.finalAccount(nil); account.OpenConns != 0 || account.ActiveDials != 0 || !account.complete() {
		t.Fatalf("the closed connection remained owned: %+v", account)
	}
}
