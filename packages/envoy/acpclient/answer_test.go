package acpclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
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
	why := errors.New("the caller's own reason")
	for name, tc := range map[string]struct {
		end        func(context.CancelCauseFunc, *agent)
		want, also error
	}{
		"the caller stops it":              {func(stop context.CancelCauseFunc, _ *agent) { stop(nil) }, context.Canceled, nil},
		"the caller stops it and says why": {func(stop context.CancelCauseFunc, _ *agent) { stop(why) }, context.Canceled, why},
		"the connection ends":              {func(_ context.CancelCauseFunc, a *agent) { _ = a.conn.Close() }, ErrLost, nil},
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
				if !errors.Is(err, tc.want) || errors.Is(err, ErrNotSent) {
					t.Errorf("the call = %v, want %v for a call that was under way", err, tc.want)
				}
				if tc.also != nil && !errors.Is(err, tc.also) {
					t.Errorf("the call = %v, and it lost the caller's reason", err)
				}
				var answered *acp.RequestError
				if errors.As(err, &answered) {
					t.Errorf("the call = %v, which reads as an answer of the agent: %v", err, answered)
				}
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
			why := errors.New("the caller's own reason")
			ctx, stop := context.WithCancelCause(t.Context())
			stop(why)
			err := call(ctx, c, s)
			for _, want := range []error{ErrNotSent, context.Canceled, why} {
				if !errors.Is(err, want) {
					t.Errorf("the call = %v, want it to read as %v", err, want)
				}
			}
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
}
