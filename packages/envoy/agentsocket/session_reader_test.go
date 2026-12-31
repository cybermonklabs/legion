package agentsocket_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
)

var _ agentsession.SocketSessionReader = agentsocket.ReadSession

func TestReadSessionGivesTheReplyForm(t *testing.T) {
	const session, alias = "A", "subagent~QQ~task"
	want := map[string]agentsession.SocketSession{
		"absent": {Session: session, Reply: agentsession.ReplyAbsent},
		"alias":  {Session: session, Reply: agentsession.ReplyGiven, ReplyAddress: alias},
		"null":   {Session: session, Reply: agentsession.ReplyNull},
	}
	for _, tc := range agentsockettest.ReplyAddressCases(session, alias) {
		t.Run(tc.Name, func(t *testing.T) {
			fixture := agentsockettest.New(t)
			fixture.Script("GET", "/session", agentsockettest.Session(session, tc.Member))
			got, err := agentsocket.ReadSession(t.Context(), fixture.Path)
			if err != nil || got != want[tc.Name] {
				t.Fatalf("ReadSession = %+v, %v; want %+v", got, err, want[tc.Name])
			}
			if requests := fixture.Requests(); len(requests) != 1 || requests[0].Path != "/session" {
				t.Fatalf("requests = %+v, want one GET /session", requests)
			}
		})
	}
}

func TestReadSessionPassesTheSocketsErrorThrough(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		fixture := agentsockettest.New(t)
		fixture.Script("GET", "/session", agentsockettest.FirstBindingStarts()[0])
		_, err := agentsocket.ReadSession(t.Context(), fixture.Path)
		if e, ok := err.(*agentsocket.Error); !ok || e.Code != "no_session" || e.Status != 503 {
			t.Fatalf("error = %#v, want the socket's *agentsocket.Error no_session 503", err)
		}
	})
	t.Run("closed", func(t *testing.T) {
		fixture := agentsockettest.New(t)
		fixture.Stop()
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		_, err := agentsocket.ReadSession(ctx, fixture.Path)
		if e, ok := err.(*agentsocket.Error); !ok || e.Code != "not_connected" {
			t.Fatalf("error = %#v, want *agentsocket.Error not_connected", err)
		}
	})
}

func TestReadSessionStopsASocketThatDoesNotAnswerAfter10s(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "envoy-silent-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "socket")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var held []net.Conn
	t.Cleanup(func() {
		_ = listener.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range held {
			_ = conn.Close()
		}
	})
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, conn)
			mu.Unlock()
		}
	}()
	start := time.Now()
	_, err = agentsocket.ReadSession(t.Context(), path)
	waited := time.Since(start)
	if e, ok := err.(*agentsocket.Error); !ok || e.Code != "not_connected" {
		t.Fatalf("error = %#v, want *agentsocket.Error not_connected", err)
	}
	if waited < 9500*time.Millisecond || waited > 12*time.Second {
		t.Fatalf("ReadSession gave up after %v, want 10 s", waited)
	}
}
