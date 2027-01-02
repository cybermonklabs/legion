package stream

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

const wait = 5 * time.Second

type logRecorder struct {
	mu    sync.Mutex
	lines []string
}

func (r *logRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (r *logRecorder) Handle(_ context.Context, record slog.Record) error {
	line := record.Message
	record.Attrs(func(attr slog.Attr) bool {
		line += " " + attr.String()
		return true
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, line)
	return nil
}

func (r *logRecorder) WithAttrs([]slog.Attr) slog.Handler { panic("stream derived a logger") }
func (r *logRecorder) WithGroup(string) slog.Handler      { panic("stream derived a logger") }

func (r *logRecorder) Lines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.lines)
}

type harness struct {
	t        *testing.T
	listener *Listener
	logs     *logRecorder
	cancel   context.CancelFunc
}

type harnessOptions struct {
	addr         string
	rpcTimeout   time.Duration
	launcherWait time.Duration
}

func startListener(t *testing.T, options harnessOptions) *harness {
	t.Helper()
	if options.addr == "" {
		options.addr = "tcp://127.0.0.1:0"
	}
	if options.rpcTimeout == 0 {
		options.rpcTimeout = wait
	}
	logs := &logRecorder{}
	ctx, cancel := context.WithCancel(context.Background())
	listener, err := Listen(ctx, options.addr, Options{
		RPCTimeout:   options.rpcTimeout,
		LauncherWait: options.launcherWait,
		Log:          slog.New(logs),
	})
	if err != nil {
		cancel()
		t.Fatalf("Listen(%q): %v", options.addr, err)
	}
	h := &harness{t: t, listener: listener, logs: logs, cancel: cancel}
	t.Cleanup(h.stop)
	return h
}

func (h *harness) stop() {
	h.t.Helper()
	h.cancel()
	select {
	case <-h.listener.Closed():
	case <-time.After(wait):
		h.t.Fatal("the listener did not shut down after its context ended")
	}
}

var testHello = shimwire.LauncherHello{Token: "launcher-token", Sandbox: "legion-legion-legion-208", Role: "tester", PodUID: "pod-1", LauncherID: "l-1"}

func (h *harness) acceptLaunchers() *launcherServe {
	h.t.Helper()
	served := &launcherServe{frames: make(chan shimwire.Frame, 4)}
	h.listener.SetLauncherResolver(func(shimwire.LauncherHello) (LauncherHandler, shimwire.LauncherHelloAck, string) {
		return served, shimwire.LauncherHelloAck{}, ""
	})
	return served
}

func (h *harness) connect() *peer {
	h.t.Helper()
	p := dial(h.t, h.listener.Addr())
	p.send(testHello)
	p.expect(shimwire.TypeLauncherHelloAck)
	return p
}

type peer struct {
	t      *testing.T
	conn   net.Conn
	frames chan shimwire.Frame
	closed chan struct{}
	writer *shimwire.Writer
}

func dial(t *testing.T, addr string) *peer {
	t.Helper()
	network, address, err := parseAddr(addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	conn, err := net.DialTimeout(network, address, wait)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	return newPeer(t, conn)
}

func newPeer(t *testing.T, conn net.Conn) *peer {
	t.Helper()
	p := &peer{
		t:      t,
		conn:   conn,
		frames: make(chan shimwire.Frame, 64),
		closed: make(chan struct{}),
		writer: shimwire.NewWriter(conn),
	}
	go func() {
		defer close(p.closed)
		reader := shimwire.NewReader(conn)
		for {
			line, err := reader.ReadLine()
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				t.Errorf("the daemon wrote a line that is not a frame: %v", err)
				return
			}
			p.frames <- frame
		}
	}()
	t.Cleanup(func() { conn.Close() })
	return p
}

func (p *peer) writeRaw(text string) {
	p.t.Helper()
	if _, err := io.WriteString(p.conn, text); err != nil {
		p.t.Fatalf("peer write: %v", err)
	}
}

func (p *peer) send(frame shimwire.Frame) {
	p.t.Helper()
	if err := p.writer.WriteFrame(frame); err != nil {
		p.t.Fatalf("peer write %s: %v", frame.FrameType(), err)
	}
}

func (p *peer) expect(frameType string) shimwire.Frame {
	p.t.Helper()
	select {
	case frame := <-p.frames:
		if frame.FrameType() != frameType {
			p.t.Fatalf("the daemon sent %s (%#v), want %s", frame.FrameType(), frame, frameType)
		}
		return frame
	case <-p.closed:
		p.t.Fatalf("the daemon closed the connection while %s was expected", frameType)
	case <-time.After(wait):
		p.t.Fatalf("the daemon sent no %s within the wait", frameType)
	}
	return nil
}

func (p *peer) awaitClosed() {
	p.t.Helper()
	select {
	case <-p.closed:
	case <-time.After(wait):
		p.t.Fatal("the daemon did not close the connection")
	}
	select {
	case frame := <-p.frames:
		p.t.Fatalf("the daemon sent %s before closing", frame.FrameType())
	default:
	}
}

func shortSocketPath(t *testing.T) string {
	t.Helper()
	return testtmp.Socket(t, "worker-stream.sock")
}

func mustJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	return encoded
}
