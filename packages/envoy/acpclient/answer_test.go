package acpclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
)

// calls is each call that waits for an answer of the agent, by the method it sends.
var calls = map[string]func(context.Context, *Conn, *Session) error{
	acp.AgentMethodAuthenticate: func(ctx context.Context, c *Conn, _ *Session) error {
		_, err := c.Authenticate(ctx, acp.AuthenticateRequest{MethodId: "m"})
		return err
	},
	acp.AgentMethodSessionList: func(ctx context.Context, c *Conn, _ *Session) error {
		_, err := c.ListSessions(ctx, acp.ListSessionsRequest{})
		return err
	},
	acp.AgentMethodSessionNew: func(ctx context.Context, c *Conn, _ *Session) error {
		_, err := c.New(ctx, acp.NewSessionRequest{Cwd: "/w", McpServers: []acp.McpServer{}})
		return err
	},
	acp.AgentMethodSessionResume: func(ctx context.Context, c *Conn, _ *Session) error {
		_, err := c.Resume(ctx, "ses-1", ReopenRequest{Cwd: "/w"})
		return err
	},
	acp.AgentMethodSessionLoad: func(ctx context.Context, c *Conn, _ *Session) error {
		_, err := c.Load(ctx, "ses-1", ReopenRequest{Cwd: "/w"})
		return err
	},
	acp.AgentMethodSessionPrompt: func(ctx context.Context, _ *Conn, s *Session) error {
		_, err := s.Prompt(ctx, acp.PromptRequest{Prompt: []acp.ContentBlock{acp.TextBlock("x")}})
		return err
	},
	acp.AgentMethodSessionClose: func(ctx context.Context, _ *Conn, s *Session) error { return s.Close(ctx) },
	acp.AgentMethodSessionSetConfigOption: func(ctx context.Context, _ *Conn, s *Session) error {
		return s.SetOption(ctx, "model", "m")
	},
	legionacp.MethodSteering: func(ctx context.Context, _ *Conn, s *Session) error {
		return s.Steer(ctx, []acp.ContentBlock{acp.TextBlock("x")}, nil)
	},
	"_probe/call": func(ctx context.Context, c *Conn, _ *Session) error {
		_, err := c.Call(ctx, "_probe/call", nil)
		return err
	},
}

// everyCall is calls, and the two that send a notification and wait for no answer.
func everyCall() map[string]func(context.Context, *Conn, *Session) error {
	all := maps.Clone(calls)
	all[acp.AgentMethodSessionCancel] = func(ctx context.Context, _ *Conn, s *Session) error { return s.Cancel(ctx) }
	all["_probe/notify"] = func(ctx context.Context, c *Conn, _ *Session) error { return c.Notify(ctx, "_probe/notify", nil) }
	return all
}

// everything offers each method that the package asks an agent's leave for.
func everything() acp.AgentCapabilities {
	offered := resumeAndLoad
	offered.SessionCapabilities.Close = &acp.SessionCloseCapabilities{}
	return offered
}

// A call that the agent did not answer says why, and holds no *acp.RequestError, which would say
// that the agent did. In each case the agent has read the request and answers nothing.
func TestACallWithNoAnswerSaysWhy(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		end   func(context.CancelCauseFunc, *agent)
		want  error
		words string
	}{
		"the caller stops it": {func(stop context.CancelCauseFunc, _ *agent) { stop(nil) }, context.Canceled, ""},
		// As errgroup does, where the agent refused another call. Each code has a name of its own.
		"the agent refused another call": {func(stop context.CancelCauseFunc, _ *agent) {
			stop(&acp.RequestError{Code: -32002, Message: "another session is gone"})
		}, context.Canceled, "another session is gone"},
		"the agent has no such method for another call": {func(stop context.CancelCauseFunc, _ *agent) {
			stop(&acp.RequestError{Code: -32601, Message: "another method"})
		}, context.Canceled, "another method"},
		"the connection ends": {func(_ context.CancelCauseFunc, a *agent) { _ = a.conn.Close() }, ErrLost, ""},
	} {
		for method, call := range calls {
			t.Run(name+"/"+method, func(t *testing.T) {
				t.Parallel()
				c, a := connect(t, everything(), steeringMeta(t), newRecorder())
				s := newSession(t, c, a, "ses-1", "")
				ctx, stop := context.WithCancelCause(t.Context())
				defer stop(nil)
				done := make(chan error, 1)
				go func() { done <- call(ctx, c, s) }()
				a.next(method)
				tc.end(stop, a)

				var err error
				select {
				case err = <-done:
				case <-time.After(wait):
					t.Fatalf("the call did not return within %s", wait)
				}
				if tc.want == ErrLost {
					wantLost(t, c, err)
					return
				}
				if errors.Is(err, ErrNotSent) {
					t.Errorf("the call = %v, and it was under way", err)
				}
				wantStopped(t, err, tc.want, tc.words)
			})
		}
	}
}

// brokenInput is a connection whose agent can no longer be written to, once broken is set.
type brokenInput struct {
	net.Conn
	broken atomic.Bool
}

func (b *brokenInput) Write(p []byte) (int, error) {
	if b.broken.Load() {
		return 0, io.ErrClosedPipe
	}
	return b.Conn.Write(p)
}

// A failed write ends the connection, also where the agent's output still stands, and the call
// that it failed says so.
func TestAFailedWriteEndsTheConnection(t *testing.T) {
	t.Parallel()
	for method, call := range everyCall() {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			a, clientEnd := startAgent(t, everything(), steeringMeta(t))
			rw := &brokenInput{Conn: clientEnd}
			c, err := Connect(t.Context(), rw, Options{Handler: newRecorder()})
			if err != nil {
				t.Fatalf("Connect = %v", err)
			}
			t.Cleanup(func() { _ = c.Close() })
			s := newSession(t, c, a, "ses-1", "")
			rw.broken.Store(true)
			wantLost(t, c, call(t.Context(), c, s))
			if !errors.Is(c.Err(), io.ErrClosedPipe) {
				t.Errorf("Err = %v, want the write's own cause", c.Err())
			}
		})
	}
}

// wantStopped holds err to be a stop of the caller, with its cause in words and in no other way.
func wantStopped(t *testing.T, err, reason error, words string) {
	t.Helper()
	if !errors.Is(err, reason) || !strings.Contains(err.Error(), words) {
		t.Errorf("the call = %v, want %v with the words %q", err, reason, words)
	}
	var answered *acp.RequestError
	if errors.As(err, &answered) {
		t.Errorf("the call = %v, which reads as an answer of the agent: %v", err, answered)
	}
	for _, named := range []error{ErrNoSession, ErrNotOffered, ErrNoSteering, ErrBusy, ErrLost} {
		if errors.Is(err, named) {
			t.Errorf("the call = %v, which reads as %v", err, named)
		}
	}
}

// wantLost holds err to be a lost connection's, and Done and Err to say the same by then.
func wantLost(t *testing.T, c *Conn, err error) {
	t.Helper()
	select {
	case <-c.Done():
	default:
		t.Error("the call returned, and Done is still open")
	}
	if !errors.Is(err, ErrLost) || c.Err() == nil || !errors.Is(err, c.Err()) {
		t.Errorf("the call = %v with Err = %v, want ErrLost with that cause", err, c.Err())
	}
	var answered *acp.RequestError
	if errors.As(err, &answered) {
		t.Errorf("the call = %v, which reads as an answer of the agent: %v", err, answered)
	}
}

// A call whose ctx had ended before it began sends nothing, and says so.
func TestACallWithAnEndedContextSendsNothing(t *testing.T) {
	t.Parallel()
	for method, call := range everyCall() {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			c, a := connect(t, everything(), steeringMeta(t), newRecorder())
			s := newSession(t, c, a, "ses-1", "")
			// The caller's cause is the agent's answer to another call, as errgroup makes it.
			ctx, stop := context.WithCancelCause(t.Context())
			stop(&acp.RequestError{Code: -32002, Message: "another call's answer"})
			err := call(ctx, c, s)
			if !errors.Is(err, ErrNotSent) {
				t.Errorf("the call = %v, want ErrNotSent", err)
			}
			wantStopped(t, err, context.Canceled, "another call's answer")
			a.quiet(100 * time.Millisecond)
		})
	}
}

// An answer of the agent stays one, also where the caller stopped or the connection ended at the
// same moment. The two answers below have codes that the SDK's own errors have too.
func TestAnAnswerOfTheAgentStaysOne(t *testing.T) {
	t.Parallel()
	c, a := connect(t, resumeAndLoad, nil, newRecorder())
	stopped, stop := context.WithCancel(t.Context())
	stop()
	refusal := &acp.RequestError{Code: -32601, Message: "Method not found", Data: json.RawMessage(`{"method":"x"}`)}
	failure := &acp.RequestError{Code: -32603, Message: "Internal error", Data: json.RawMessage(`{"details":"x"}`)}

	holds := func(ctx context.Context, answer *acp.RequestError) {
		t.Helper()
		var got *acp.RequestError
		if err := c.answer(ctx, answer); !errors.As(err, &got) || got != answer {
			t.Errorf("answer(%v) = %v, and the agent's answer is gone", answer, err)
		} else if errors.Is(err, context.Canceled) != (ctx.Err() != nil) {
			t.Errorf("answer(%v) = %v, and it is wrong about the caller's stop", answer, err)
		}
	}
	holds(t.Context(), refusal)
	holds(stopped, refusal)
	holds(stopped, failure)
	// With nothing ended, even an answer in the SDK's own shape is the agent's.
	holds(t.Context(), &acp.RequestError{Code: -32603, Message: "Internal error", Data: json.RawMessage(`{"error":"x"}`)})

	_ = a.conn.Close()
	<-c.Done()
	holds(t.Context(), refusal)
	holds(t.Context(), failure)
	holds(t.Context(), &acp.RequestError{Code: -32603, Message: "Internal error", Data: json.RawMessage(`{"error":"x","more":1}`)})
}

// The errors that the SDK makes for a call that the caller stopped are no answer of the agent. They
// are written out here as acp-go-sdk v0.20.0 makes them, because the call itself can return first.
func TestTheSDKsOwnErrorOfAStoppedCallIsNoAnswer(t *testing.T) {
	t.Parallel()
	c, _ := connect(t, resumeAndLoad, nil, newRecorder())
	ctx, stop := context.WithCancel(t.Context())
	stop()
	for _, made := range []*acp.RequestError{
		{Code: -32800, Message: "Request cancelled"},
		{Code: -32603, Message: "Internal error", Data: json.RawMessage(`{"error":"context canceled"}`)},
	} {
		var answered *acp.RequestError
		if err := c.answer(ctx, made); !errors.Is(err, context.Canceled) || errors.As(err, &answered) {
			t.Errorf("answer(%v) = %v, want context.Canceled and no answer of the agent", made, err)
		}
	}
}

// A reply that is there when the caller stops is given to it.
func TestAReplyIsWorthMoreThanTheStop(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancel(t.Context())
	stop()
	for range 100 {
		replied := make(chan reply[int], 1)
		replied <- reply[int]{value: 7}
		if r, ok := first(ctx, replied); !ok || r.value != 7 {
			t.Fatalf("first = %+v, %t, and a reply was there", r, ok)
		}
	}
}

// The end of the connection does not stop the turn: nothing tells the agent to. The transport still
// stands here when the package sees the end, as it does for a moment on every loss.
func TestTheEndOfTheConnectionSendsNoCancel(t *testing.T) {
	t.Parallel()
	c, a := connect(t, everything(), nil, newRecorder())
	s := newSession(t, c, a, "ses-1", "")
	go func() {
		_, _ = s.Prompt(t.Context(), acp.PromptRequest{Prompt: []acp.ContentBlock{acp.TextBlock("x")}})
	}()
	a.next(acp.AgentMethodSessionPrompt)
	c.end(nil)
	a.quiet(200 * time.Millisecond)
	// The control: the agent still reads, so it would have seen one.
	if err := s.Cancel(t.Context()); err != nil {
		t.Fatalf("Cancel = %v", err)
	}
	a.next(acp.AgentMethodSessionCancel)
}

// Connect gives up as every other call does, and closes the connection.
func TestConnectGivesUp(t *testing.T) {
	t.Parallel()
	reads := func(conn net.Conn) { _, _ = io.Copy(io.Discard, conn) }
	soon := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), 100*time.Millisecond)
	}
	never := func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }
	ended := func() (context.Context, context.CancelFunc) {
		ctx, stop := context.WithCancel(context.Background())
		stop()
		return ctx, stop
	}
	for name, tc := range map[string]struct {
		ctx      func() (context.Context, context.CancelFunc)
		agent    func(net.Conn)
		want     error
		answered bool
	}{
		"the agent never answers": {soon, reads, context.DeadlineExceeded, false},
		"the agent never reads":   {soon, func(net.Conn) {}, context.DeadlineExceeded, false},
		"the context had ended":   {ended, reads, ErrNotSent, false},
		"the agent ends":          {never, func(conn net.Conn) { _, _ = conn.Read(make([]byte, 1<<16)); _ = conn.Close() }, ErrLost, false},
		"the agent refuses": {never, func(conn net.Conn) {
			lines := newLineScanner(conn)
			lines.Scan()
			var m message
			_ = json.Unmarshal(lines.Bytes(), &m)
			_, _ = conn.Write([]byte(`{"jsonrpc":"2.0","id":` + string(*m.ID) + `,"error":{"code":-32000,"message":"Authentication required"}}` + "\n"))
		}, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := tc.ctx()
			defer cancel()
			clientEnd, agentEnd := net.Pipe()
			defer agentEnd.Close()
			go tc.agent(agentEnd)
			done := make(chan error, 1)
			go func() {
				_, err := Connect(ctx, clientEnd, Options{Handler: newRecorder()})
				done <- err
			}()
			var err error
			select {
			case err = <-done:
			case <-time.After(wait):
				t.Fatalf("Connect did not return within %s", wait)
			}
			var answered *acp.RequestError
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) || errors.As(err, &answered) != tc.answered {
				t.Errorf("Connect = %v, want %v, an answer of the agent: %t", err, tc.want, tc.answered)
			}
			_ = clientEnd.SetWriteDeadline(time.Now().Add(time.Second))
			if _, err := clientEnd.Write([]byte("x")); !errors.Is(err, io.ErrClosedPipe) {
				t.Errorf("a write after Connect failed = %v, want the connection closed", err)
			}
		})
	}
}
