package agentsocket_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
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

func TestResolveRefusesOnDraft11SessionRefusals(t *testing.T) {
	t.Parallel()
	for _, r := range agentsockettest.SessionRefusals() {
		t.Run(r.Name, func(t *testing.T) {
			t.Parallel()
			fixture := agentsockettest.New(t)
			fixture.Script("GET", "/session", r.Answer)
			env := agentsessiontest.Case{Env: map[string]string{"ENVOY_AGENT_SOCKET": fixture.Path, "OMP_SESSION_ID": agentsessiontest.SessionA}}
			d, err := agentsession.Resolve(t.Context(), env.Lookup(), nil, agentsocket.ReadSession)
			var failed *agentsession.SocketSessionError
			var e *agentsocket.Error
			if !errors.As(err, &failed) || !errors.As(err, &e) || e.Code != r.Code || e.Status != r.Status || e.Detail != r.Detail || e.Retryable != r.Retryable {
				t.Fatalf("Resolve error = %v; want a *SocketSessionError around the socket's %s %d, Envoy's text %q, retryable %t", err, r.Code, r.Status, r.Detail, r.Retryable)
			}
			if d.Session != "" || d.ReplyAddress != "" {
				t.Fatalf("Resolve gave session %q and reply address %q; want none, and no variable in their place", d.Session, d.ReplyAddress)
			}
		})
	}
}

func TestTheSocketCasesNameSessionIDs(t *testing.T) {
	t.Parallel()
	cases := map[string]*agentsockettest.Server{
		"reconnect":            agentsockettest.NewReconnectCase(t),
		"first binding":        agentsockettest.NewFirstBindingCase(t, agentsockettest.FirstBindingStarts()[0]),
		"lost write":           agentsockettest.NewLostWriteCase(t, "/subscribe"),
		"lost before write":    agentsockettest.NewLostBeforeWriteCase(t, "/subscribe", 1),
		"grant":                agentsockettest.NewGrantCase(t).Server,
		"invalid subscription": agentsockettest.NewInvalidSubscriptionCase(t, agentsockettest.InvalidSubscriptions()[0]),
	}
	for i, answer := range agentsockettest.UngrantedSessions() {
		s := agentsockettest.New(t)
		s.Script("GET", "/session", answer)
		cases[fmt.Sprintf("ungranted session %d", i)] = s
	}
	for name, s := range cases {
		sessions := 0
		for range 4 {
			answer, err := agentsocket.ReadSession(t.Context(), s.Path)
			if err != nil {
				continue
			}
			sessions++
			if _, err := (agentsession.Detection{Socket: s.Path}).WithSocketSession(answer); err != nil {
				t.Errorf("%s: GET /session names %q, which the command does not take as a session: %v", name, answer.Session, err)
			}
		}
		if sessions == 0 {
			t.Errorf("%s: no GET /session of four answered a session", name)
		}
	}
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
