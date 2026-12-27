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

// Only an answer that says the agent took the message is a success. The outcomes come from the
// steering convention (legionacp), and "failed" is what codex-acp 2.18.0 answers for a steer it
// could not take.
func TestSteerReadsEveryOutcome(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		answer  string
		wantErr bool
		idle    bool
	}{
		{name: "injected", answer: `{"outcome":"injected"}`},
		{name: "promptRequired", answer: `{"outcome":"promptRequired","reason":"noRunningTurn"}`, wantErr: true, idle: true},
		{name: "failed", answer: `{"outcome":"failed"}`, wantErr: true},
		{name: "startedNewTurn", answer: `{"outcome":"startedNewTurn"}`, wantErr: true},
		{name: "one this package does not know", answer: `{"outcome":"queuedForLater"}`, wantErr: true},
		{name: "no outcome at all", answer: `{}`, wantErr: true},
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
			if (err != nil) != tc.wantErr {
				t.Fatalf("Steer answered %q = %v, want an error: %t", tc.answer, err, tc.wantErr)
			}
			if errors.Is(err, ErrIdle) != tc.idle {
				t.Fatalf("Steer answered %q = %v, want ErrIdle: %t", tc.answer, err, tc.idle)
			}
		})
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
