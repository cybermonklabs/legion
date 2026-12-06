package privacy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

const (
	HeldLinesMax = 100_000
	HeldBytesMax = 64 << 20
	// OutputChunkMax bounds the one uncommitted piece of stderr in memory. Long lines are
	// consecutive rows, without an added delimiter; public replay concatenates their exact bytes.
	OutputChunkMax = 64 << 10
	// StopFlushAfter is ten seconds less than the daemon pod's 30-second default grace:
	// deployment repository legion/main.go declareDaemon, read at 65f7472cf144 on 2026-12-06,
	// leaves PodSpec.TerminationGracePeriodSeconds unset (Kubernetes defaults it to 30).
	StopFlushAfter = 20 * time.Second
)

// IdentifierKeys is the closed set of attributes safe in the daemon's public output. Message,
// time and level are slog metadata, not attributes. In particular error, err, reason, text,
// paths, URLs and bodies are deliberately absent. A new key is content until added here.
var IdentifierKeys = map[string]bool{
	"project": true, "issue": true, "role": true, "claim": true, "session": true,
	"pod": true, "sandbox": true, "phase": true, "state": true, "closing_since": true,
	"repository": true, "branch": true, "head": true, "code": true, "count": true,
	"duration": true, "generation": true, "incarnation": true, "delivery": true,
	"round": true, "sequence": true, "pid": true, "length": true,
}

// HeldOutput is a durable FIFO, opened without migrations by the output parent. A missing
// table is an ordinary failed operation: only the child's hold-protected Migrate creates it.
// Implementations must honor cancellation; a state read can decide an uncommitted line while
// the table is absent or the database is unavailable.
type HeldOutput interface {
	Stats(context.Context) (int64, int64, error)
	// A retry keeps the same reserved sequence, including after a lost commit reply.
	AppendOnce(context.Context, *int64, []byte) error
	// Next retires rows already written and returns the oldest remaining row. A decided
	// sequence fences an INSERT whose reply was lost before its row can be retired.
	Next(context.Context, int64, int64) (int64, []byte, bool, error)
}

type OutputOptions struct {
	Store  HeldOutput
	Output io.Writer
	// Input optionally registers the pipe before its first state frame can arrive. Copy
	// supplies it otherwise; a wrapper registers it first to snapshot already-queued bytes.
	Input   io.Reader
	Project string
	// Disabled is exactly the no-dispatch_url case: every byte passes and no store is read.
	Disabled bool
	// Hold must not block. The process wrapper coalesces control writes on a separate goroutine.
	Hold           func(bool)
	MaxLines       int64
	MaxBytes       int64
	StopAfter      time.Duration
	AttemptTimeout time.Duration
	RetryMin       time.Duration
	RetryMax       time.Duration
}

// OutputGate has one stderr consumer and an independent state/control path. Observe and Stop
// never acquire the consumer's store lock, and neither waits for a database operation or stderr.
// Copy owns at most one bounded fragment; its reader cannot read the next until that fragment
// has been committed or decided. BufferedReader's bounded lookahead is the only other raw RAM.
type OutputGate struct {
	o               OutputOptions
	mu              sync.Mutex
	version         uint64
	public          bool
	changed         chan struct{}
	stopped         time.Time
	operationCancel context.CancelFunc
	writeMu         sync.Mutex
	diagnostic      *slog.Logger
	readBytes       atomic.Int64
	queued          func() int64
	cutoff          int64
}

func NewOutputGate(o OutputOptions) *OutputGate {
	if o.Output == nil {
		o.Output = io.Discard
	}
	if o.MaxLines <= 0 {
		o.MaxLines = HeldLinesMax
	}
	if o.MaxBytes <= 0 {
		o.MaxBytes = HeldBytesMax
	}
	if o.StopAfter <= 0 {
		o.StopAfter = StopFlushAfter
	}
	if o.AttemptTimeout <= 0 {
		o.AttemptTimeout = time.Second
	}
	if o.RetryMin <= 0 {
		o.RetryMin = 50 * time.Millisecond
	}
	if o.RetryMax <= 0 {
		o.RetryMax = 5 * time.Second
	}
	g := &OutputGate{o: o, public: o.Disabled, changed: make(chan struct{}), diagnostic: slog.New(slog.NewJSONHandler(o.Output, nil))}
	if o.Input != nil {
		g.queued = func() int64 { return outputQueuedBytes(o.Input) }
	}
	return g
}

func (g *OutputGate) wakeLocked() { close(g.changed); g.changed = make(chan struct{}) }

// Observe receives completed reads, not launch freshness verdicts. An outage retains the last
// successful state's output rule indefinitely. Cancellation at stop is not a deciding read.
func (g *OutputGate) Observe(r Read) {
	if r.Err != nil || r.At.IsZero() {
		return
	}
	switch r.Privacy.State {
	case dispatch.PrivacyPublic, dispatch.PrivacyClosing, dispatch.PrivacyPrivate:
	default:
		return
	}
	g.mu.Lock()
	previousPublic := g.public
	g.version++
	g.public = r.Privacy.State == dispatch.PrivacyPublic
	g.cutoff = g.readBytes.Load()
	if g.queued != nil {
		g.cutoff += g.queued()
	}
	if g.operationCancel != nil && previousPublic != g.public {
		g.operationCancel()
	}
	g.wakeLocked()
	g.mu.Unlock()
}

// Stop starts the bounded persistence grace, on a stop request OR the child's exit. The latter
// prevents an early failed boot from stranding a parent forever on an unmigrated database.
func (g *OutputGate) Stop() {
	g.mu.Lock()
	if g.stopped.IsZero() {
		g.stopped = time.Now()
		if g.operationCancel != nil {
			g.operationCancel()
		}
		g.wakeLocked()
	}
	g.mu.Unlock()
}

type outputState struct {
	version uint64
	public  bool
	changed <-chan struct{}
	stop    time.Time
	cutoff  int64
}

func (g *OutputGate) state() outputState {
	g.mu.Lock()
	defer g.mu.Unlock()
	return outputState{g.version, g.public, g.changed, g.stopped, g.cutoff}
}

// writeAt authorizes one line at a state boundary, after any preceding output write finishes.
// A read that arrived during a store call invalidates the old decision before any new write.
// The state mutex is never held during output I/O.
func (g *OutputGate) writeAt(line []byte, s outputState, pastStop bool) (bool, error) {
	g.writeMu.Lock()
	defer g.writeMu.Unlock()
	g.mu.Lock()
	currentPastStop := !g.stopped.IsZero() && !time.Now().Before(g.stopped.Add(g.o.StopAfter))
	valid := g.version == s.version && currentPastStop == pastStop
	g.mu.Unlock()
	if !valid {
		return false, nil
	}
	n, err := g.o.Output.Write(line)
	if err == nil && n != len(line) {
		return true, io.ErrShortWrite
	}
	return true, err
}

// Diagnostic is only for the independent, typed state protocol. Callers must not pass an error
// or a response body. Its fixed message and identifier attributes never pass through held stderr.
func (g *OutputGate) Diagnostic(level slog.Level, message string, attrs ...any) {
	g.writeMu.Lock()
	defer g.writeMu.Unlock()
	g.diagnostic.Log(context.Background(), level, message, attrs...)
}

// Identifiers returns a slog line with content attributes removed, or the length of a non-slog
// fragment. Message-only external loggers must use ContentHandler/LogWriter in the child: their
// formatted message is content, not an inventory-checked daemon message.
func Identifiers(line []byte) ([]byte, bool) {
	fields := make(map[string]json.RawMessage)
	decoder := json.NewDecoder(bytes.NewReader(line))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return lengthLine(len(line)), true
	}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return lengthLine(len(line)), true
		}
		key, ok := token.(string)
		if !ok || fields[key] != nil {
			return lengthLine(len(line)), true
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return lengthLine(len(line)), true
		}
		fields[key] = value
	}
	if _, err := decoder.Token(); err != nil {
		return lengthLine(len(line)), true
	}
	if decoder.Decode(new(json.RawMessage)) != io.EOF {
		return lengthLine(len(line)), true
	}
	if fields["time"] == nil || fields["level"] == nil || fields["msg"] == nil {
		return lengthLine(len(line)), true
	}
	content := false
	for key := range fields {
		if key == "time" || key == "level" || key == "msg" {
			continue
		}
		value := bytes.TrimSpace(fields[key])
		if !IdentifierKeys[key] || len(value) == 0 || value[0] == '{' || value[0] == '[' {
			delete(fields, key)
			content = true
		}
	}
	if !content {
		return line, false
	}
	result, err := json.Marshal(fields)
	if err != nil {
		return lengthLine(len(line)), true
	}
	return append(result, '\n'), true
}

func lengthLine(n int) []byte {
	line, _ := json.Marshal(struct {
		Level   string `json:"level"`
		Message string `json:"msg"`
		Length  int    `json:"length"`
	}{"INFO", "daemon output withheld", n})
	return append(line, '\n')
}

// Copy drains stderr before the wrapper waits/reaps the child. Reads are demand-driven: at a
// full store, no request for the next fragment is made. State reads wake store retries even if
// the child is blocked in a write. On stop the normal bound no longer prevents pipe draining.
func (g *OutputGate) Copy(input io.Reader) error {
	if g.o.Disabled {
		_, err := io.Copy(g.o.Output, input)
		return err
	}
	g.mu.Lock()
	if g.queued == nil {
		g.queued = func() int64 { return outputQueuedBytes(input) }
	}
	g.mu.Unlock()
	reader := bufio.NewReaderSize(outputCountReader{Reader: input, total: &g.readBytes}, OutputChunkMax)
	request := make(chan struct{})
	type fragment struct {
		line []byte
		err  error
	}
	incoming := make(chan fragment)
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			select {
			case <-done:
				return
			case <-request:
			}
			line, err := reader.ReadSlice('\n')
			// ReadSlice's bytes stay valid until the next request; no copying is needed.
			if errors.Is(err, bufio.ErrBufferFull) {
				err = nil
			}
			select {
			case incoming <- fragment{line, err}:
			case <-done:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	var pending []byte
	var pendingSequence int64
	// At most one emitted row and one unacknowledged pending INSERT need retirement.
	// No further held insert starts until both are retired, so this state stays bounded.
	var writtenSequence, decidedSequence int64
	var heldAt uint64
	var consumed int64
	var readErr error
	var waiting bool
	var flushed uint64
	var lines, size int64
	var statsKnown bool
	var held bool
	var storeWarned bool
	var fullWarned bool
	var fallback int64
	var fragmenting bool
	var flushContinuation bool
	backoff := g.o.RetryMin
	setHold := func(value bool) {
		if held != value {
			held = value
			if g.o.Hold != nil {
				g.o.Hold(value)
			}
		}
	}
	settle := func() {
		fragmenting = unterminated(pending) && readErr == nil
		pending = nil
		pendingSequence = 0
		backoff = g.o.RetryMin
	}
	holdAndWait := func(full bool, state outputState, delay time.Duration) {
		setHold(true)
		if full {
			if !fullWarned {
				g.Diagnostic(slog.LevelWarn, "privacy: held output store is full", "project", g.o.Project, "count", lines)
				fullWarned = true
			}
		} else if !storeWarned {
			g.Diagnostic(slog.LevelWarn, "privacy: held output store refuses writes", "project", g.o.Project, "count", lines+1)
			storeWarned = true
		}
		g.pause(state, delay)
	}
	// A receipt synchronizes an uncertain INSERT before retirement. Next may return another
	// row, but it remains in the table; only a deciding read's drain writes such a row.
	tryRetire := func() error {
		ctx, cancel := g.attempt()
		_, _, _, err := g.o.Store.Next(ctx, writtenSequence, decidedSequence)
		cancel()
		if err == nil {
			writtenSequence, decidedSequence = 0, 0
			statsKnown = false
		}
		return err
	}
	defer setHold(false)
	defer func() {
		if fallback != 0 {
			g.Diagnostic(slog.LevelError, "held lines written as identifiers at stop", "project", g.o.Project, "count", fallback)
		}
	}()
	for {
		s := g.state()
		pastStop := !s.stop.IsZero() && !time.Now().Before(s.stop.Add(g.o.StopAfter))
		// A decision drains the old FIFO before the uncommitted fragment or a new stderr read.
		if s.version > flushed && !pastStop {
			if g.o.Store != nil {
				ctx, cancel := g.attempt()
				seq, line, ok, err := g.o.Store.Next(ctx, writtenSequence, decidedSequence)
				cancel()
				if err == nil {
					writtenSequence, decidedSequence = 0, 0
					if ok {
						out := line
						if !s.public {
							out, _ = Identifiers(line)
							if flushContinuation {
								out = lengthLine(len(line))
							}
						}
						written, err := g.writeAt(out, s, pastStop)
						if err != nil {
							return err
						}
						if !written {
							continue
						}
						flushContinuation = unterminated(line)
						// Next retires this emitted row before reading another one, in the
						// same database round trip. A lost reply never replays it here.
						writtenSequence = seq
						if seq == pendingSequence {
							settle()
						}
						statsKnown = false
						continue
					}
					flushed = s.version
					lines, size, statsKnown = 0, 0, true
				} else if missingHeldTable(err) {
					// Only undefined_table proves there are no old rows. The child's normal
					// migration creates it later, under the project's existing hold.
					flushed = s.version
					lines, size, statsKnown = 0, 0, false
				} else {
					// The read still decides uncommitted bytes. Inaccessible committed
					// rows remain durable and are retried, in FIFO order, at a later read;
					// a DB outage cannot prevent a public boot error from being reported.
					flushed = s.version
					statsKnown = false
				}
			}
		}
		if pending != nil {
			identifiers, content := pending, false
			if !s.public || pastStop {
				identifiers, content = Identifiers(pending)
			}
			decided := s.version > heldAt || (s.version != 0 && consumed <= s.cutoff)
			public := s.public
			if fragmenting && (!public || pastStop) {
				content = true
				identifiers = lengthLine(len(pending))
			}
			if !content || public || decided || pastStop {
				out := pending
				if content && (!public || pastStop) {
					out = identifiers
				}
				written, err := g.writeAt(out, s, pastStop)
				if err != nil {
					return err
				}
				if !written {
					continue
				}
				if content && pastStop {
					fallback++
				}
				if pendingSequence != 0 && !pastStop {
					decidedSequence = pendingSequence
				}
				settle()
				setHold(false)
				continue
			}
			if g.o.Store != nil && (writtenSequence != 0 || decidedSequence != 0) {
				if err := tryRetire(); err != nil {
					if g.changedSince(s) {
						continue
					}
					holdAndWait(false, s, backoff)
					backoff = min(2*backoff, g.o.RetryMax)
					continue
				}
			}
			if !statsKnown && g.o.Store != nil && s.stop.IsZero() {
				ctx, cancel := g.attempt()
				n, b, err := g.o.Store.Stats(ctx)
				cancel()
				if err == nil {
					lines, size, statsKnown = n, b, true
				} else if !missingHeldTable(err) {
					if g.changedSince(s) {
						continue
					}
					holdAndWait(false, s, backoff)
					backoff = min(2*backoff, g.o.RetryMax)
					continue
				}
			}
			if statsKnown && pendingSequence == 0 && s.stop.IsZero() && (lines >= g.o.MaxLines || size+int64(len(pending)) > g.o.MaxBytes) {
				holdAndWait(true, s, g.o.RetryMax)
				continue
			}
			if g.o.Store != nil {
				retried := pendingSequence != 0
				ctx, cancel := g.attempt()
				err := g.o.Store.AppendOnce(ctx, &pendingSequence, pending)
				cancel()
				if err == nil {
					lines++
					size += int64(len(pending))
					if retried {
						statsKnown = false
					}
					settle()
					storeWarned = false
					continue
				}
				statsKnown = false
				if g.changedSince(s) {
					continue
				}
			}
			holdAndWait(false, s, backoff)
			backoff = min(2*backoff, g.o.RetryMax)
			continue
		}
		if readErr != nil && !pastStop && g.o.Store != nil && (writtenSequence != 0 || decidedSequence != 0) {
			if err := tryRetire(); err != nil {
				if g.changedSince(s) {
					continue
				}
				g.pause(s, backoff)
				backoff = min(2*backoff, g.o.RetryMax)
				continue
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return readErr
		}
		if !statsKnown && g.o.Store != nil && !s.public && s.stop.IsZero() {
			ctx, cancel := g.attempt()
			n, b, err := g.o.Store.Stats(ctx)
			cancel()
			if err == nil {
				lines, size, statsKnown = n, b, true
			}
		}
		full := statsKnown && (lines >= g.o.MaxLines || size >= g.o.MaxBytes)
		if full && s.stop.IsZero() && !s.public {
			holdAndWait(true, s, g.o.RetryMax)
			continue
		}
		if !full && !storeWarned {
			setHold(false)
			fullWarned = false
		}
		if !waiting {
			select {
			case request <- struct{}{}:
				waiting = true
			case <-s.changed:
				continue
			}
		}
		select {
		case f := <-incoming:
			waiting = false
			pending, readErr = f.line, f.err
			consumed += int64(len(pending))
			heldAt = g.state().version
			if len(pending) == 0 {
				pending = nil
			}
		case <-s.changed:
		}
	}
}

func unterminated(line []byte) bool {
	return len(line) != 0 && line[len(line)-1] != '\n'
}

func (g *OutputGate) changedSince(previous outputState) bool {
	current := g.state()
	return current.version != previous.version || !current.stop.Equal(previous.stop)
}

func missingHeldTable(err error) bool {
	var state interface{ SQLState() string }
	return errors.As(err, &state) && state.SQLState() == "42P01"
}

type outputCountReader struct {
	io.Reader
	total *atomic.Int64
}

func (r outputCountReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.total.Add(int64(n))
	return n, err
}

func (g *OutputGate) attempt() (context.Context, context.CancelFunc) {
	g.mu.Lock()
	defer g.mu.Unlock()
	deadline := time.Now().Add(g.o.AttemptTimeout)
	if !g.stopped.IsZero() {
		deadline = minTime(deadline, g.stopped.Add(g.o.StopAfter))
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	g.operationCancel = cancel
	return ctx, func() {
		g.mu.Lock()
		g.operationCancel = nil
		g.mu.Unlock()
		cancel()
	}
}
func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
func (g *OutputGate) pause(s outputState, delay time.Duration) {
	if !s.stop.IsZero() {
		delay = min(delay, max(0, time.Until(s.stop.Add(g.o.StopAfter))))
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-s.changed:
	case <-timer.C:
	}
}
