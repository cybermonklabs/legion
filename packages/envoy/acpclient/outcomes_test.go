package acpclient

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
)

// Each answer a Steer can get is a different thing for the caller to do, so each has a name of
// its own. "failed" is what codex-acp 2.18.0 answers for a steer it could not take; the other
// three are the steering convention's.
func TestSteerReadsEveryOutcome(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer string
		want   error
	}{
		{name: "injected", answer: `{"outcome":"injected"}`},
		{name: "promptRequired", answer: `{"outcome":"promptRequired","reason":"noRunningTurn"}`, want: ErrIdle},
		{name: "promptRequired without a reason", answer: `{"outcome":"promptRequired"}`, want: ErrIdle},
		{name: "promptRequired, and a stop holds it", answer: `{"outcome":"promptRequired","reason":"stopped"}`, want: ErrHeld},
		{name: "failed", answer: `{"outcome":"failed"}`, want: ErrSteerRefused},
		{name: "startedNewTurn", answer: `{"outcome":"startedNewTurn"}`, want: ErrSteerStartedTurn},
		{name: "one this package does not know", answer: `{"outcome":"queuedForLater"}`, want: ErrSteerUnknown},
		{name: "no outcome at all", answer: `{}`, want: ErrSteerUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, a := connect(t, resumeAndLoad, steeringMeta(t), newRecorder())
			s := newSession(t, c, a, "ses-1", "")
			done := make(chan error, 1)
			go func() { done <- s.Steer(t.Context(), []acp.ContentBlock{acp.TextBlock("take this")}, nil) }()

			m := a.next(legionacp.MethodSteering)
			a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, string(*m.ID), tc.answer))

			err := <-done
			if tc.want == nil {
				if err != nil {
					t.Fatalf("Steer answered %q = %v, want it taken", tc.answer, err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("Steer answered %q = %v, want %v", tc.answer, err, tc.want)
			}
			// Each name is its own: no other answer may read as this one.
			for _, other := range []error{ErrIdle, ErrHeld, ErrSteerRefused, ErrSteerStartedTurn, ErrSteerUnknown} {
				if other != tc.want && errors.Is(err, other) {
					t.Errorf("Steer answered %q reads as %v as well as %v", tc.answer, other, tc.want)
				}
			}
		})
	}
}

// Legion's launcher refuses some messages for good. A caller that keeps a message until it is in the
// conversation must be able to tell these from a refusal that another try can change.
func TestARefusalForGoodHasAName(t *testing.T) {
	t.Parallel()
	for reason, want := range map[string]bool{"taken_back": true, "plan_mode": true, "session_busy": false, "shell_busy": false} {
		for method, call := range map[string]func(*Session) error{
			legionacp.MethodSteering: func(s *Session) error {
				return s.Steer(t.Context(), []acp.ContentBlock{acp.TextBlock("take this")}, nil)
			},
			acp.AgentMethodSessionPrompt: func(s *Session) error {
				_, err := s.Prompt(t.Context(), acp.PromptRequest{Prompt: []acp.ContentBlock{acp.TextBlock("take this")}})
				return err
			},
		} {
			t.Run(method+" "+reason, func(t *testing.T) {
				t.Parallel()
				c, a := connect(t, resumeAndLoad, steeringMeta(t), newRecorder())
				done := make(chan error, 1)
				go func() { done <- call(c.Session("joined-1")) }()
				m := a.next(method)
				if !containsString(string(m.Params), `"sessionId":"joined-1"`) {
					t.Errorf("the call names another session than the joined one: %s", m.Params)
				}
				a.replyError(m.ID, -32600, "refused", fmt.Sprintf(`{"reason":%q}`, reason))
				if err := <-done; err == nil || errors.Is(err, ErrNeverTaken) != want {
					t.Errorf("%s answered with the reason %s = %v, ErrNeverTaken: want %t", method, reason, err, want)
				}
			})
		}
	}
}

// A caller that stops its own call reads its own cause, not the SDK's stand-in error. The SDK
// answers a request whose ctx ended with a *acp.RequestError of its own, so without this a caller
// cannot tell its own cancellation from the agent's refusal.
func TestACallTheCallerStoppedReadsAsCancelled(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		call func(*testing.T, *Conn, *Session, context.Context) error
		wait string
	}{
		{
			name: "Resume",
			wait: acp.AgentMethodSessionResume,
			call: func(_ *testing.T, c *Conn, _ *Session, ctx context.Context) error {
				_, err := c.Resume(ctx, "ses-1", ReopenRequest{Cwd: "/w"})
				return err
			},
		},
		{
			name: "Load",
			wait: acp.AgentMethodSessionLoad,
			call: func(_ *testing.T, c *Conn, _ *Session, ctx context.Context) error {
				_, err := c.Load(ctx, "ses-1", ReopenRequest{Cwd: "/w"})
				return err
			},
		},
		{
			name: "Steer",
			wait: legionacp.MethodSteering,
			call: func(_ *testing.T, _ *Conn, s *Session, ctx context.Context) error {
				return s.Steer(ctx, []acp.ContentBlock{acp.TextBlock("x")}, nil)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, a := connect(t, resumeAndLoad, steeringMeta(t), newRecorder())
			s := newSession(t, c, a, "ses-1", "")

			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- tc.call(t, c, s, ctx) }()

			// The agent takes the request and answers nothing, so only the caller's ctx ends it.
			a.next(tc.wait)
			cancel()

			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("%s that the caller stopped = %v, want errors.Is(err, context.Canceled)", tc.name, err)
				}
			case <-time.After(wait):
				t.Fatalf("%s did not return within %s of its ctx being cancelled", tc.name, wait)
			}
		})
	}
}

// The control: the same calls, answered by the agent, carry no cancellation.
func TestControlAnAnsweredCallIsNotCancelled(t *testing.T) {
	t.Parallel()
	c, a := connect(t, resumeAndLoad, steeringMeta(t), newRecorder())
	done := make(chan error, 1)
	go func() {
		_, err := c.Resume(t.Context(), "ses-1", ReopenRequest{Cwd: "/w"})
		done <- err
	}()
	m := a.next(acp.AgentMethodSessionResume)
	a.replyError(m.ID, -32002, "Session not found: ses-1", `{"sessionId":"ses-1"}`)
	err := <-done
	if errors.Is(err, context.Canceled) {
		t.Fatalf("an answered Resume read as cancelled: %v", err)
	}
	if !errors.Is(err, ErrNoSession) {
		t.Fatalf("Resume = %v, want ErrNoSession", err)
	}
}
