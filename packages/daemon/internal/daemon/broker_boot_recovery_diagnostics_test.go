package daemon

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// bootDiagnostics captures sanitized JSONL in bounded memory. Only finish touches the sink,
// after the driver has stopped its producers. The phase and timeline zero are read at capture,
// not persistence, so late dial callbacks keep their original socket joins.
type bootDiagnostics struct {
	mu          sync.Mutex
	writer      io.Writer
	chunks      [][]byte
	integrity   bootDiagnosticIntegrity
	sealed      bool
	activeDials int64
	dialChanged chan struct{}
	dialer      net.Dialer
	arm, name   string
	phase       atomic.Value
	start       atomic.Pointer[time.Time]
}

const (
	bootDiagnosticChunkBytes  = 1 << 20
	bootDiagnosticBudgetBytes = 256 << 20
)

// Counts describe encoded JSONL bytes, including each terminating newline. Unencodable
// records count as lost lines but have no encoded byte length. Unwritten counts retained
// lines whose newline was not persisted; write errors also fail a fully written last line.
type bootDiagnosticIntegrity struct {
	KeptLines         int64 `json:"kept_lines"`
	KeptBytes         int64 `json:"kept_bytes"`
	LostLines         int64 `json:"lost_lines"`
	LostBytes         int64 `json:"lost_bytes"`
	Unencodable       int64 `json:"unencodable"`
	FlushedLines      int64 `json:"flushed_lines"`
	FlushedBytes      int64 `json:"flushed_bytes"`
	Unwritten         int64 `json:"unwritten"`
	BudgetBytes       int64 `json:"budget_bytes"`
	WriteErrors       int64 `json:"write_errors"`
	DrainErrors       int64 `json:"drain_errors"`
	LateLines         int64 `json:"late_lines"`
	ActiveDials       int64 `json:"active_dials"`
	ProducersQuiesced bool  `json:"producers_quiesced"`
}

func (a bootDiagnosticIntegrity) complete() bool {
	return a.ProducersQuiesced && a.ActiveDials == 0 && a.DrainErrors == 0 &&
		a.KeptLines > 0 && a.LostLines == 0 && a.LostBytes == 0 && a.LateLines == 0 && a.Unencodable == 0 && a.WriteErrors == 0 &&
		a.Unwritten == 0 && a.FlushedLines == a.KeptLines && a.FlushedBytes == a.KeptBytes
}

// Only the proxy's own Rewrite installs this holder; no incoming header supplies its value.
type bootDiagnosticRequestIDKey struct{}

// bootDiagnosticCallKey carries locally generated metadata for every outgoing call. Unlike the
// proxy's mutable request-ID holder, these values stay with a dial after its request has returned.
type bootDiagnosticCallKey struct{}

type bootDiagnosticCall struct {
	requestID       int64
	caller, process string
}

// bootNetOperation is one net.OpError's operation and network, each kept only when it is one of
// the standard library's own words; a net.OpError's addresses are never read.
type bootNetOperation struct {
	Operation string `json:"operation"`
	Network   string `json:"network"`
}

// bootErrorFacts is all a record keeps of an error: its class, every errno in its tree, each
// net.OpError's operation and network and each os.SyscallError's call, in the order unwrapping
// meets them, whether a deadline, a cancellation, a timeout or TLS is in it, and a process's exit
// code and signal. It holds no error's text, no address, no URL and no other field of an error.
type bootErrorFacts struct {
	Class      string             `json:"class"`
	Errnos     []int              `json:"errnos,omitempty"`
	NetOps     []bootNetOperation `json:"net_ops,omitempty"`
	Syscalls   []string           `json:"syscalls,omitempty"`
	Deadline   bool               `json:"deadline"`
	Canceled   bool               `json:"canceled"`
	Timeout    bool               `json:"timeout"`
	TLS        bool               `json:"tls"`
	ExitCode   *int               `json:"exit_code,omitempty"`
	ExitSignal *int               `json:"exit_signal,omitempty"`
}

// bootDiagnostic is one line of transport-errors.jsonl. Side is the end that failed where the
// observer can tell it, else unknown; Context is the state of the failed request's own context.
// Intentional marks the run's own close or stop; CleanupRequested, a component end after the run
// signalled it. Errors are reduced to bootErrorFacts when the event is stamped.
type bootDiagnostic struct {
	Time             time.Time       `json:"time"`
	Arm              string          `json:"arm"`
	Case             string          `json:"case"`
	Phase            string          `json:"phase"`
	Seconds          *float64        `json:"seconds,omitempty"`
	Component        string          `json:"component"`
	Operation        string          `json:"operation"`
	Side             string          `json:"side"`
	Direction        string          `json:"direction"`
	Sidecar          *int            `json:"sidecar,omitempty"`
	ConnectionID     int64           `json:"connection_id,omitempty"`
	RequestID        int64           `json:"request_id,omitempty"`
	LocalTCPPort     int             `json:"local_tcp_port,omitempty"`
	RemoteTCPPort    int             `json:"remote_tcp_port,omitempty"`
	Caller           string          `json:"caller,omitempty"`
	Process          string          `json:"process,omitempty"`
	Context          string          `json:"context,omitempty"`
	Intentional      bool            `json:"intentional"`
	CleanupRequested bool            `json:"cleanup_requested"`
	Error            *bootErrorFacts `json:"error,omitempty"`
}

func newBootDiagnostics(writer io.Writer, arm, scenario string) *bootDiagnostics {
	d := &bootDiagnostics{writer: writer, arm: bootDiagnosticLabel(arm, "base", "candidate"),
		name:      bootDiagnosticLabel(scenario, "restart", "replace", "all", "upgrade", "stall", "cancel"),
		integrity: bootDiagnosticIntegrity{BudgetBytes: bootDiagnosticBudgetBytes}}
	d.setPhase("setup")
	return d
}

func (d *bootDiagnostics) setPhase(phase string) { d.phase.Store(phase) }

// begin is the case's timeline zero: each later record names its seconds since it, as each
// sidecar's cpu.stat read does.
func (d *bootDiagnostics) begin(start time.Time) {
	d.start.Store(&start)
	d.setPhase("t+0s")
}

// event stamps site with the time, arm, case and phase of the moment it is called, so a caller
// that must first finish its own closes can capture later with the moment of the failure.
func (d *bootDiagnostics) event(site bootDiagnostic, cause error) bootDiagnostic {
	site.Time, site.Arm, site.Case, site.Phase = time.Now().UTC(), d.arm, d.name, d.phase.Load().(string)
	if start := d.start.Load(); start != nil {
		seconds := site.Time.Sub(*start).Seconds()
		site.Seconds = &seconds
	}
	if cause != nil {
		facts := bootDescribeError(cause)
		site.Error = &facts
	}
	return site
}

func (d *bootDiagnostics) record(site bootDiagnostic, cause error) { d.capture(d.event(site, cause)) }

// capture never touches the sink, including encoding failure and post-seal loss. Its mutex
// protects bounded memory only; finish releases it before invoking any external writer.
func (d *bootDiagnostics) capture(event bootDiagnostic) {
	line, err := json.Marshal(event)
	d.mu.Lock()
	defer d.mu.Unlock()
	if err != nil {
		d.integrity.LostLines++
		d.integrity.Unencodable++
		if d.sealed {
			d.integrity.LateLines++
		}
		return
	}
	size := int64(len(line)) + 1
	if d.sealed || size > bootDiagnosticChunkBytes || size > d.integrity.BudgetBytes-d.integrity.KeptBytes {
		d.integrity.LostLines++
		d.integrity.LostBytes += size
		if d.sealed {
			d.integrity.LateLines++
		}
		return
	}
	line = append(line, '\n')
	d.integrity.KeptLines++
	d.integrity.KeptBytes += size
	for len(line) > 0 {
		last := len(d.chunks) - 1
		if last < 0 || len(d.chunks[last]) == cap(d.chunks[last]) {
			capacity := min(int64(bootDiagnosticChunkBytes), d.integrity.BudgetBytes-int64(len(d.chunks))*bootDiagnosticChunkBytes)
			d.chunks = append(d.chunks, make([]byte, 0, int(capacity)))
			last++
		}
		n := min(len(line), cap(d.chunks[last])-len(d.chunks[last]))
		d.chunks[last] = append(d.chunks[last], line[:n]...)
		line = line[n:]
	}
}

// finish is called once, after all capture producers have joined. Detaching the chunks keeps
// even a held sink outside capture's lock. Any unexpected late capture remains a counted loss.
func (d *bootDiagnostics) finish(producersQuiesced bool) bootDiagnosticIntegrity {
	d.mu.Lock()
	if d.sealed {
		d.integrity.DrainErrors++
		account := d.integrity
		d.mu.Unlock()
		return account
	}
	d.sealed = true
	chunks := d.chunks
	d.chunks = nil
	d.mu.Unlock()
	var lines, written, failures int64
	for _, chunk := range chunks {
		n, err := d.writer.Write(chunk)
		if n < 0 || n > len(chunk) {
			n, err = 0, io.ErrShortWrite
		}
		written += int64(n)
		lines += int64(bytes.Count(chunk[:n], []byte{'\n'}))
		if err != nil || n != len(chunk) {
			failures++
			break
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.integrity.FlushedLines, d.integrity.FlushedBytes = lines, written
	d.integrity.Unwritten = d.integrity.KeptLines - lines
	d.integrity.WriteErrors += failures
	d.integrity.ActiveDials = d.activeDials
	d.integrity.ProducersQuiesced = producersQuiesced
	return d.integrity
}

// waitDials runs only after client roots stop and the origin listener closes. A callback
// already in DialContext is counted through its final capture. A callback starting later
// cannot connect to that closed origin, so it cannot produce another dial-connected mapping.
func (d *bootDiagnostics) waitDials(ctx context.Context) bool {
	for {
		d.mu.Lock()
		if d.activeDials == 0 {
			d.mu.Unlock()
			return true
		}
		if d.dialChanged == nil {
			d.dialChanged = make(chan struct{})
		}
		changed := d.dialChanged
		d.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			d.drainFailed()
			return false
		}
	}
}

// drainFailed counts a cleanup join that did not finish, or a component that closed with an
// error. It never touches the sink, and the account stays incomplete.
func (d *bootDiagnostics) drainFailed() {
	d.mu.Lock()
	d.integrity.DrainErrors++
	d.mu.Unlock()
}

// finalAccount is the account taken after the sink is closed, so it holds a close failure, any
// capture lost after finish and the dials still active now. The account finish returns is taken
// before that close and is not the final one.
func (d *bootDiagnostics) finalAccount(closeError error) bootDiagnosticIntegrity {
	d.mu.Lock()
	defer d.mu.Unlock()
	if closeError != nil {
		d.integrity.WriteErrors++
	}
	account := d.integrity
	account.ActiveDials = d.activeDials
	return account
}

func bootDiagnosticLabel(value string, allowed ...string) string {
	if slices.Contains(allowed, value) {
		return value
	}
	return "unknown"
}

// bootTCPPort reads only the numeric TCP port; zero or an unavailable port is not a measurement.
func bootTCPPort(address net.Addr) int {
	if tcp, ok := address.(*net.TCPAddr); ok && tcp != nil && tcp.Port > 0 && tcp.Port <= 65535 {
		return tcp.Port
	}
	return 0
}

// dialContext preserves Transport's nil-hook fallback: an unconfigured net.Dialer, not the
// defaults of http.DefaultTransport. Record before TLS starts, returning the exact connection and
// error. Transport retains context values while dialing even if RoundTrip has already returned.
func (d *bootDiagnostics) dialContext(ctx context.Context, network, address string) (net.Conn, error) {
	d.mu.Lock()
	d.activeDials++
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.activeDials--
		if d.activeDials == 0 && d.dialChanged != nil {
			close(d.dialChanged)
			d.dialChanged = nil
		}
		d.mu.Unlock()
	}()
	connection, err := d.dialer.DialContext(ctx, network, address)
	if err == nil && connection != nil {
		if call, ok := ctx.Value(bootDiagnosticCallKey{}).(bootDiagnosticCall); ok {
			d.record(bootDiagnostic{Component: "transport", Operation: "dial-connected", Side: "unknown",
				Direction: "caller-to-broker", RequestID: call.requestID, Caller: call.caller, Process: call.process,
				LocalTCPPort: bootTCPPort(connection.LocalAddr())}, nil)
		}
	}
	return connection, err
}

// bootDiagnosticContext is the state of a request's own context once its call failed.
func bootDiagnosticContext(ctx context.Context) string {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "deadline"
	case errors.Is(ctx.Err(), context.Canceled):
		return "canceled"
	default:
		return "active"
	}
}

func bootDiagnosticErrorSide(ctx context.Context, err error, caller string) string {
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return caller
	}
	return "unknown"
}

func bootDiagnosticProcessState(state *os.ProcessState) *bootErrorFacts {
	if state == nil {
		return nil
	}
	code := state.ExitCode()
	facts := &bootErrorFacts{Class: "process-exit", ExitCode: &code}
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		signal := int(status.Signal())
		facts.ExitSignal = &signal
	}
	return facts
}

// bootDescribeError reads err's tree with errors.Is, errors.As and its Unwrap methods, never its
// text. Its class is the first of these that holds: deadline (a context's or a socket's), canceled,
// timeout, refused (ECONNREFUSED, or EAGAIN on a unix dial, a full listen queue), would-block (any
// other EAGAIN), reset, aborted, broken-pipe, closed (this process's own closed socket), tls,
// unexpected-eof, eof, process-exit and errno; an error that matches none stays unknown.
func bootDescribeError(err error) bootErrorFacts {
	facts := bootErrorFacts{Class: "unknown", Canceled: errors.Is(err, context.Canceled),
		Deadline: errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded)}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if state := bootDiagnosticProcessState(exit.ProcessState); state != nil {
			facts.ExitCode, facts.ExitSignal = state.ExitCode, state.ExitSignal
		}
	}
	var walk func(error)
	walk = func(current error) {
		if current == nil {
			return
		}
		// A TLS alert and net/http's handshake timeout have unexported concrete types. Match
		// only their compiled-in type identity; never serialize a type name or inspect text.
		kind := reflect.TypeOf(current)
		if kind.Kind() == reflect.Pointer {
			kind = kind.Elem()
		}
		if kind.PkgPath() == "crypto/tls" || kind.PkgPath() == "net/http" && kind.Name() == "tlsHandshakeTimeoutError" {
			facts.TLS = true
		}
		switch current := current.(type) {
		case syscall.Errno:
			if !slices.Contains(facts.Errnos, int(current)) {
				facts.Errnos = append(facts.Errnos, int(current))
			}
			// Errno.Timeout also answers true for EAGAIN, which a unix dial returns for a full
			// listen queue: only ETIMEDOUT is a timeout here.
			facts.Timeout = facts.Timeout || current == syscall.ETIMEDOUT
		case *net.OpError:
			facts.NetOps = append(facts.NetOps, bootNetOperation{
				Operation: bootDiagnosticLabel(current.Op, "dial", "listen", "accept", "read", "write", "readfrom", "writeto", "close", "set"),
				Network:   bootDiagnosticLabel(current.Net, "tcp", "tcp4", "tcp6", "unix", "unixpacket", "unixgram"),
			})
		case *os.SyscallError:
			facts.Syscalls = append(facts.Syscalls, bootDiagnosticLabel(current.Syscall, "socket", "connect", "accept", "accept4",
				"read", "write", "readv", "writev", "recvfrom", "sendto", "recvmsg", "sendmsg", "splice", "shutdown", "close",
				"getsockopt", "setsockopt"))
		case *url.Error, *os.PathError:
			// Timeout only repeats what the wrapped error reports.
		default:
			if timeout, ok := current.(interface{ Timeout() bool }); ok && timeout.Timeout() {
				facts.Timeout = true
			}
		}
		switch current := current.(type) {
		case interface{ Unwrap() []error }:
			for _, child := range current.Unwrap() {
				walk(child)
			}
		case interface{ Unwrap() error }:
			walk(current.Unwrap())
		}
	}
	walk(err)
	switch {
	case facts.Deadline:
		facts.Class = "deadline"
	case facts.Canceled:
		facts.Class = "canceled"
	case facts.Timeout:
		facts.Class = "timeout"
	case errors.Is(err, syscall.ECONNREFUSED):
		facts.Class = "refused"
	case errors.Is(err, syscall.EAGAIN):
		facts.Class = "would-block"
		if slices.Contains(facts.NetOps, bootNetOperation{Operation: "dial", Network: "unix"}) {
			facts.Class = "refused"
		}
	case errors.Is(err, syscall.ECONNRESET):
		facts.Class = "reset"
	case errors.Is(err, syscall.ECONNABORTED):
		facts.Class = "aborted"
	case errors.Is(err, syscall.EPIPE):
		facts.Class = "broken-pipe"
	case errors.Is(err, net.ErrClosed):
		facts.Class = "closed"
	case facts.TLS:
		facts.Class = "tls"
	case errors.Is(err, io.ErrUnexpectedEOF):
		facts.Class = "unexpected-eof"
	case errors.Is(err, io.EOF):
		facts.Class = "eof"
	case facts.ExitCode != nil:
		facts.Class = "process-exit"
	case len(facts.Errnos) > 0:
		facts.Class = "errno"
	}
	return facts
}

func bootUnixDialSide(err error) string {
	switch {
	case errors.Is(err, syscall.EAGAIN), errors.Is(err, syscall.ECONNREFUSED),
		errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.ECONNABORTED):
		return "sidecar"
	case errors.Is(err, syscall.EMFILE), errors.Is(err, syscall.ENFILE),
		errors.Is(err, syscall.ENOBUFS), errors.Is(err, syscall.ENOMEM):
		return "forwarder"
	default:
		return "unknown"
	}
}

// bootForwardSide uses actual read/write endpoints, not readfrom/writeto wrappers. A bare
// splice error names neither endpoint; conflicting endpoints also remain unknown.
func bootForwardSide(operations []bootNetOperation) string {
	side := "unknown"
	for _, op := range operations {
		if op.Operation != "read" && op.Operation != "write" {
			continue
		}
		next := "unknown"
		switch op.Network {
		case "unix":
			next = "sidecar"
		case "tcp", "tcp4", "tcp6":
			next = "client"
		}
		if next == "unknown" || side != "unknown" && side != next {
			return "unknown"
		}
		side = next
	}
	return side
}

func TestBootDiagnosticsDoesNotRecordErrorPayloads(t *testing.T) {
	t.Parallel()
	const payload = "credential-sentinel query-sentinel body-sentinel header-sentinel"
	unsafeURL := url.URL{
		Scheme:   "https",
		Host:     "example.invalid",
		User:     url.UserPassword("user", "password-sentinel"),
		Path:     "/private-sentinel",
		RawQuery: payload,
	}
	wrapped := &url.Error{Op: payload, URL: unsafeURL.String(),
		Err: &net.OpError{Op: payload, Net: payload, Source: &net.UnixAddr{Name: payload, Net: "unix"},
			Addr: &net.TCPAddr{IP: net.IPv4(192, 0, 2, 9), Port: 12345},
			Err:  &os.SyscallError{Syscall: payload, Err: errors.Join(syscall.ECONNREFUSED, fmt.Errorf("Authorization: Bearer %s", payload))}}}
	var output bytes.Buffer
	d := newBootDiagnostics(&output, payload, payload)
	d.record(bootDiagnostic{Component: "transport", Operation: "round-trip", Side: "unknown", Direction: "caller-to-broker", RequestID: 7},
		errors.Join(wrapped, tls.RecordHeaderError{Msg: payload}, fmt.Errorf("%s: %w", payload, context.DeadlineExceeded)))
	if account := d.finish(true); !account.complete() {
		t.Fatalf("incomplete diagnostics: %+v", account)
	}
	encoded := output.String()
	for _, secret := range []string{"credential-sentinel", "query-sentinel", "body-sentinel", "header-sentinel", "password-sentinel",
		"private-sentinel", "example.invalid", "192.0.2.9", ":12345", "Authorization", "Bearer", "https://"} {
		if strings.Contains(encoded, secret) {
			t.Errorf("the record holds %q: %s", secret, encoded)
		}
	}
	var event bootDiagnostic
	if err := json.Unmarshal(output.Bytes(), &event); err != nil {
		t.Fatal(err)
	}
	if event.Arm != "unknown" || event.Case != "unknown" {
		t.Errorf("unsafe arm or case was not replaced with unknown: %+v", event)
	}
	want := bootErrorFacts{Class: "deadline", Errnos: []int{int(syscall.ECONNREFUSED)}, Deadline: true, Timeout: true, TLS: true,
		NetOps: []bootNetOperation{{Operation: "unknown", Network: "unknown"}}, Syscalls: []string{"unknown"}}
	if event.Error == nil || event.Error.Class != want.Class || !slices.Equal(event.Error.Errnos, want.Errnos) ||
		!slices.Equal(event.Error.NetOps, want.NetOps) || !slices.Equal(event.Error.Syscalls, want.Syscalls) ||
		event.Error.Deadline != want.Deadline || event.Error.Timeout != want.Timeout || event.Error.TLS != want.TLS {
		t.Errorf("error facts = %+v, want %+v", event.Error, want)
	}
	var concurrent sync.WaitGroup
	concurrent.Go(func() {
		for range 32 {
			d.begin(time.Now())
			d.setPhase("evaluation")
		}
	})
	concurrent.Go(func() {
		for range 32 {
			_ = d.event(bootDiagnostic{Component: "transport", Operation: "round-trip"}, wrapped)
		}
	})
	concurrent.Wait()
}

func TestBootDiagnosticsPreservesWrappedErrno(t *testing.T) {
	t.Parallel()
	wrap := func(op, network, call string, err error) error {
		return &url.Error{Op: "Post", URL: "https://credential@example.invalid/?token=secret", Err: &net.OpError{Op: op, Net: network,
			Err: &os.SyscallError{Syscall: call, Err: fmt.Errorf("Authorization: Bearer secret: %w", err)}}}
	}
	deep := error(syscall.EAGAIN)
	for range 64 {
		deep = fmt.Errorf("credential-sentinel: %w", deep)
	}
	for _, row := range []struct {
		name, class, side, dialSide string
		err                         error
		errnos                      []int
		deadline, canceled, timeout bool
	}{
		{name: "a unix dial's EAGAIN is a refusal", err: wrap("dial", "unix", "connect", syscall.EAGAIN), class: "refused", side: "unknown",
			errnos: []int{int(syscall.EAGAIN)}, dialSide: "sidecar"},
		{name: "a unix dial's ECONNREFUSED is a refusal", err: wrap("dial", "unix", "connect", syscall.ECONNREFUSED), class: "refused",
			side: "unknown", errnos: []int{int(syscall.ECONNREFUSED)}, dialSide: "sidecar"},
		{name: "deep wrappers retain the errno", err: wrap("dial", "unix", "connect", deep), class: "refused", side: "unknown",
			errnos: []int{int(syscall.EAGAIN)}, dialSide: "sidecar"},
		{name: "a path wrapper cannot turn a refusal into a timeout",
			err:   &os.PathError{Op: "header-sentinel", Path: "credential-sentinel", Err: wrap("dial", "unix", "connect", syscall.EAGAIN)},
			class: "refused", side: "unknown", errnos: []int{int(syscall.EAGAIN)}, dialSide: "sidecar"},
		{name: "a local descriptor shortage is not a sidecar refusal", err: wrap("dial", "unix", "socket", syscall.EMFILE), class: "errno",
			side: "unknown", errnos: []int{int(syscall.EMFILE)}, dialSide: "forwarder"},
		{name: "EAGAIN outside a unix dial is no refusal", err: wrap("read", "tcp", "read", syscall.EAGAIN), class: "would-block",
			side: "client", errnos: []int{int(syscall.EAGAIN)}},
		{name: "a sidecar's reset inside the client's readfrom is the sidecar's",
			err:   &net.OpError{Op: "readfrom", Net: "tcp4", Err: wrap("read", "unix", "read", syscall.ECONNRESET)},
			class: "reset", side: "sidecar", errnos: []int{int(syscall.ECONNRESET)}},
		{name: "a client's write inside the sidecar's writeto is the client's",
			err:   &net.OpError{Op: "writeto", Net: "unix", Err: wrap("write", "tcp4", "write", syscall.EPIPE)},
			class: "broken-pipe", side: "client", errnos: []int{int(syscall.EPIPE)}},
		{name: "a bare splice names no end", err: wrap("readfrom", "tcp4", "splice", syscall.ECONNRESET), class: "reset", side: "unknown",
			errnos: []int{int(syscall.ECONNRESET)}},
		{name: "joined errors keep each errno",
			err:   errors.Join(wrap("dial", "unix", "connect", syscall.ECONNREFUSED), wrap("write", "tcp", "write", syscall.EPIPE)),
			class: "refused", side: "client", errnos: []int{int(syscall.ECONNREFUSED), int(syscall.EPIPE)}},
		{name: "joined reads of both ends name no end",
			err:   errors.Join(wrap("read", "unix", "read", syscall.ECONNRESET), wrap("write", "tcp", "write", syscall.EPIPE)),
			class: "reset", side: "unknown", errnos: []int{int(syscall.ECONNRESET), int(syscall.EPIPE)}},
		{name: "a context deadline outranks a refusal beside it",
			err:   errors.Join(wrap("dial", "unix", "connect", syscall.ECONNREFUSED), fmt.Errorf("secret: %w", context.DeadlineExceeded)),
			class: "deadline", side: "unknown", errnos: []int{int(syscall.ECONNREFUSED)}, deadline: true, timeout: true},
		{name: "a cancellation stays apart from a deadline", err: errors.Join(wrap("read", "tcp", "read", syscall.ECONNRESET), context.Canceled),
			class: "canceled", side: "client", errnos: []int{int(syscall.ECONNRESET)}, canceled: true},
		{name: "a socket deadline", err: wrap("read", "unix", "read", os.ErrDeadlineExceeded), class: "deadline", side: "sidecar",
			deadline: true, timeout: true},
		{name: "ETIMEDOUT is a timeout", err: wrap("dial", "unix", "connect", syscall.ETIMEDOUT), class: "timeout", side: "unknown",
			errnos: []int{int(syscall.ETIMEDOUT)}, timeout: true},
		{name: "eof", err: fmt.Errorf("secret: %w", io.EOF), class: "eof", side: "unknown"},
		{name: "unexpected eof", err: io.ErrUnexpectedEOF, class: "unexpected-eof", side: "unknown"},
		{name: "this process's own close", err: &net.OpError{Op: "read", Net: "tcp4", Err: net.ErrClosed}, class: "closed", side: "client"},
		{name: "tls", err: tls.RecordHeaderError{Msg: "private TLS payload"}, class: "tls", side: "unknown"},
		{name: "an unknown error stays unknown", err: errors.New("overload: Authorization: Bearer private"), class: "unknown", side: "unknown"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			facts := bootDescribeError(row.err)
			if facts.Class != row.class || !slices.Equal(facts.Errnos, row.errnos) || facts.Deadline != row.deadline ||
				facts.Canceled != row.canceled || facts.Timeout != row.timeout {
				t.Errorf("facts = %+v, want class %s, errnos %v, deadline %t, canceled %t, timeout %t",
					facts, row.class, row.errnos, row.deadline, row.canceled, row.timeout)
			}
			if side := bootForwardSide(facts.NetOps); side != row.side {
				t.Errorf("side = %s, want %s", side, row.side)
			}
			if row.dialSide != "" {
				if side := bootUnixDialSide(row.err); side != row.dialSide {
					t.Errorf("dial side = %s, want %s", side, row.dialSide)
				}
			}
		})
	}
}
