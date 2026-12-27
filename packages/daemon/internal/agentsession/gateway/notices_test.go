package gateway

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"runtime"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// An idle stream holds no buffer of live events: a gateway with many idle streams holds memory
// for what it has to send, not liveBuffer slots each. Not parallel: it reads the process's heap.
// Control: a stream that makes its live buffer up front holds about 56 KiB, 56 MiB for 1,000.
func TestIdleStreamsHoldNoLiveBuffer(t *testing.T) {
	heap := func() int64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	before := heap()
	streams := make([]*stream, 1000)
	for i := range streams {
		streams[i] = newStream(nil, uuid.New(), 1)
	}
	if grew := heap() - before; grew > 8<<20 {
		t.Fatalf("1,000 idle streams hold %d KiB, want under 8 MiB", grew>>10)
	}
	runtime.KeepAlive(streams)
}

func TestClosedSessionsStreamRetiresAndSessionContinues(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	c.initialize()
	sid := c.newSession()
	r.g.mu.Lock()
	var s *stream
	for s = range r.g.streams[sid] {
	}
	r.g.mu.Unlock()
	if s == nil {
		t.Fatal("the connection holds no stream of the session it made")
	}
	closeDone := make(chan error, 1)
	go func() {
		_, err := c.conn.CloseSession(c.ctx, acp.CloseSessionRequest{SessionId: acp.SessionId(sid.String())})
		closeDone <- err
	}()
	request := r.waitEvent(sid, event.KindStopRequested, nil)
	body, err := event.Decode[event.StopRequested](request.Body)
	if err != nil {
		t.Fatal(err)
	}
	completion := r.write(sid, mustEvent(t, event.KindStopComplete, event.AuthorDriver, event.StopComplete{RequestSeq: request.Seq, DeliveryID: body.DeliveryID}))[0]
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("session/close did not answer after completion")
	}
	c.mu.Lock()
	notifications := append([]legionacp.StopComplete(nil), c.stops...)
	c.mu.Unlock()
	if len(notifications) != 1 || notifications[0].Seq != completion {
		t.Fatalf("notifications before close response = %+v; want stop completion %d", notifications, completion)
	}
	r.g.mu.Lock()
	inGateway := len(r.g.streams[sid])
	r.g.mu.Unlock()
	s.c.mu.Lock()
	_, inConn := s.c.streams[sid]
	s.c.mu.Unlock()
	if inGateway != 0 || inConn {
		t.Fatalf("the completed close retained %d gateway streams and connection stream = %v", inGateway, inConn)
	}
	p := c.prompt(sid, "continue", "after-close")
	input := r.waitInput(sid, "after-close")
	r.startTurn(sid, 1, input)
	r.endTurn(sid, 1, event.CodeDone, input)
	if _, end := p.wait(t); end.Turn != 1 {
		t.Fatalf("continued prompt ended in turn %d", end.Turn)
	}
}

type stoppingLog struct {
	Log
	notices chan sessionlog.Notice
}

func (l *stoppingLog) Follow(context.Context, string) (<-chan sessionlog.Notice, error) {
	return l.notices, nil
}

// A gateway whose commit notices stop while it serves ends its serving with ErrNoticesStopped, on
// stdio and on a listener, rather than serving streams that no longer move. Control: a gateway that
// only logs the stop serves on until its context ends, and neither call returns.
func TestAGatewayWhoseNoticesStopEndsItsServing(t *testing.T) {
	t.Parallel()
	person := event.Person("notices@example.com")
	for _, tc := range []struct {
		name  string
		serve func(t *testing.T, g *Gateway) func() error
	}{
		{"stdio", func(t *testing.T, g *Gateway) func() error {
			in, client := io.Pipe()
			t.Cleanup(func() { _ = client.Close() })
			return func() error { return g.ServeStdio(t.Context(), in, io.Discard) }
		}},
		{"listener", func(t *testing.T, g *Gateway) func() error {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			return func() error {
				return g.Serve(t.Context(), ln, []access.Caller{{Actor: person, Token: []byte("notices-token")}})
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := &stoppingLog{notices: make(chan sessionlog.Notice)}
			g, err := New(t.Context(), l, Options{StdioActor: person, Logger: slog.New(slog.DiscardHandler)})
			if err != nil {
				t.Fatal(err)
			}
			serve := tc.serve(t, g)
			served := make(chan error, 1)
			go func() { served <- serve() }()
			close(l.notices)
			select {
			case err := <-served:
				if !errors.Is(err, ErrNoticesStopped) {
					t.Fatalf("serving ended with %v, want ErrNoticesStopped", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the gateway still serves 10 s after its commit notices stopped")
			}
		})
	}
}
