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

	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type bootHeldDiagnosticSink struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	calls   atomic.Int64
	output  bytes.Buffer
}

func (w *bootHeldDiagnosticSink) Write(data []byte) (int, error) {
	w.calls.Add(1)
	w.once.Do(func() { close(w.entered) })
	<-w.release
	return w.output.Write(data)
}

func TestBootDiagnosticsHeldSinkDoesNotBlockTLSOrCapture(t *testing.T) {
	t.Parallel()
	sink := &bootHeldDiagnosticSink{entered: make(chan struct{}), release: make(chan struct{})}
	var release sync.Once
	defer release.Do(func() { close(sink.release) })
	d := newBootDiagnostics(sink, "candidate", "all")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	transport := &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		DialContext: d.dialContext, DisableKeepAlives: true, TLSHandshakeTimeout: 5 * time.Second}
	defer transport.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, bootDiagnosticCallKey{}, bootDiagnosticCall{requestID: 7, caller: "fixture"})
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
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
	if sink.calls.Load() != 0 {
		t.Fatal("a network callback invoked the diagnostic sink")
	}
	finished := make(chan bootDiagnosticIntegrity, 1)
	go func() { finished <- d.finish(false) }()
	testwait.Receive(t, "the final flush to reach the held sink", sink.entered)
	captured := make(chan struct{})
	go func() {
		d.record(bootDiagnostic{Component: "transport", Operation: "round-trip"}, context.DeadlineExceeded)
		close(captured)
	}()
	testwait.Receive(t, "a post-seal capture to return while the sink is held", captured)
	release.Do(func() { close(sink.release) })
	account := testwait.Receive(t, "the final flush to end once the sink is released", finished)
	if account.LostLines != 1 || account.LateLines != 1 || account.LostBytes == 0 || account.complete() {
		t.Fatalf("post-seal loss was not accounted: %+v", account)
	}
	var mapping bootDiagnostic
	if err := json.Unmarshal(sink.output.Bytes(), &mapping); err != nil {
		t.Fatal(err)
	}
	if mapping.RequestID != 7 || mapping.LocalTCPPort == 0 || mapping.Operation != "dial-connected" {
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

func TestBootDiagnosticsHeldSinkDoesNotBlockForwarderShutdown(t *testing.T) {
	t.Parallel()
	socket := testtmp.Socket(t, "refused.sock")
	sidecar, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	sidecar.SetUnlinkOnClose(false)
	if err := sidecar.Close(); err != nil {
		t.Fatal(err)
	}
	front, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer front.Close()
	sink := &bootHeldDiagnosticSink{entered: make(chan struct{}), release: make(chan struct{})}
	defer close(sink.release)
	d := newBootDiagnostics(sink, "candidate", "all")
	forwarder := bootRoundRobin(front, []string{socket}, d)
	client, err := net.Dial("tcp4", front.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx := testwait.Context(t)
	if deadline, bounded := ctx.Deadline(); bounded {
		if err := client.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := io.Copy(io.Discard, client); err != nil {
		t.Fatal(err)
	}
	if !forwarder.closeAndWait(ctx) {
		t.Fatal("forwarder shutdown waited on the held diagnostic sink")
	}
	if sink.calls.Load() != 0 {
		t.Fatal("a forwarder callback invoked the held diagnostic sink")
	}
	var output bytes.Buffer
	d.writer = &output
	account := d.finish(true)
	if !account.complete() {
		t.Fatalf("forwarder shutdown lost evidence: %+v", account)
	}
	decoder := json.NewDecoder(&output)
	mapping, refusal, shutdown := false, false, false
	for {
		var event bootDiagnostic
		if err := decoder.Decode(&event); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if event.Operation == "accept-connected" {
			mapping = event.ConnectionID == 1 && event.Sidecar != nil && *event.Sidecar == 0 && event.RemoteTCPPort != 0
		}
		if event.Operation == "dial" {
			refusal = event.Error != nil && event.Error.Class == "refused" && event.Side == "sidecar"
		}
		if event.Operation == "accept" {
			shutdown = event.Intentional
		}
	}
	if !mapping || !refusal || !shutdown {
		t.Fatalf("missing final captures: mapping=%t refusal=%t shutdown=%t", mapping, refusal, shutdown)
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
	// failed close and a dial still active reach only the account taken after the close.
	d.record(bootDiagnostic{Component: "transport", Operation: "round-trip"}, io.EOF)
	d.mu.Lock()
	d.activeDials = 1
	d.mu.Unlock()
	account := d.finalAccount(io.ErrClosedPipe)
	if account.complete() || account.LateLines != 1 || account.LostLines != 1 || account.WriteErrors != 1 || account.ActiveDials != 1 {
		t.Fatalf("the final account missed what followed the flush: %+v", account)
	}
	clean := newBootDiagnostics(&bytes.Buffer{}, "candidate", "all")
	clean.record(bootDiagnostic{Component: "transport", Operation: "round-trip"}, io.EOF)
	clean.finish(true)
	if account := clean.finalAccount(nil); !account.complete() {
		t.Fatalf("a clean close made the final account incomplete: %+v", account)
	}
}

func TestBootDiagnosticsWaitDialsCountsADialThatDoesNotEnd(t *testing.T) {
	t.Parallel()
	d := newBootDiagnostics(io.Discard, "candidate", "all")
	if !d.waitDials(testwait.Context(t)) {
		t.Fatal("waitDials failed with no dial active")
	}
	d.mu.Lock()
	d.activeDials = 1
	d.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if d.waitDials(ctx) {
		t.Fatal("waitDials reported a dial that never ended as stopped")
	}
	if account := d.finalAccount(nil); account.DrainErrors != 1 || account.ActiveDials != 1 || account.complete() {
		t.Fatalf("the unfinished dial was not accounted: %+v", account)
	}
}
