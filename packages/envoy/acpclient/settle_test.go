package acpclient

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

const chunk = `{"sessionId":"ses-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":%q}}}`

// Load, Resume and a Prompt that fails each return after the handler had the updates that came
// before the answer. The handler is held on the first update, so a call that does not wait returns
// while it is held.
func TestAnswersWaitForTheUpdatesBeforeThem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, method string
		fails        bool
		call         func(*testing.T, *Conn) error
	}{
		{"Load", acp.AgentMethodSessionLoad, false, func(t *testing.T, c *Conn) error {
			_, err := c.Load(t.Context(), "ses-1", ReopenRequest{Cwd: "/w"})
			return err
		}},
		{"Resume", acp.AgentMethodSessionResume, false, func(t *testing.T, c *Conn) error {
			_, err := c.Resume(t.Context(), "ses-1", ReopenRequest{Cwd: "/w"})
			return err
		}},
		{"a failed Prompt", acp.AgentMethodSessionPrompt, true, func(t *testing.T, c *Conn) error {
			s := &Session{c: c, id: "ses-1"}
			_, err := s.Prompt(t.Context(), acp.PromptRequest{Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newRecorder()
			h.holdAt(1)
			c, a := connect(t, resumeAndLoad, nil, h)
			done := make(chan error, 1)
			go func() { done <- tc.call(t, c) }()
			m := a.next(tc.method)
			a.update(fmt.Sprintf(chunk, "one"))
			a.update(fmt.Sprintf(chunk, "two"))
			if tc.fails {
				a.replyError(m.ID, -32603, "Internal error", `{"errorKind":"overloaded"}`)
			} else {
				a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{}}`, string(*m.ID)))
			}

			select {
			case err := <-done:
				h.release()
				t.Fatalf("it returned (%v) while the handler was held on the first of two updates", err)
			case <-time.After(200 * time.Millisecond):
			}
			h.release()
			err := <-done
			if (err != nil) != tc.fails {
				t.Fatalf("the call = %v, want an error: %t", err, tc.fails)
			}
			if got := h.count(); got != 2 {
				t.Fatalf("the handler had %d updates when it returned, want 2", got)
			}
		})
	}
}

// After ErrBacklog the handler gets what the queue held and nothing later, so it never sees a gap.
func TestBacklogLeavesNoGap(t *testing.T) {
	t.Parallel()
	h := newRecorder()
	h.holdAt(1)
	c, a := connect(t, resumeAndLoad, nil, h)
	go func() {
		for i := range backlogSize + 200 {
			if a.tryUpdate(fmt.Sprintf(chunk, fmt.Sprint(i))) != nil {
				return
			}
		}
	}()
	select {
	case <-c.Done():
	case <-time.After(wait):
		t.Fatalf("the connection did not end within %s", wait)
	}
	h.release()
	h.awaitUpdates(t, backlogSize)
	for i, u := range h.all() {
		if want := fmt.Sprintf(`"text":"%d"`, i); !strings.Contains(string(u.Raw), want) {
			t.Fatalf("update %d is %s, want %s", i, u.Raw, want)
		}
	}
}

// Err names why reading the agent ended, and not only that it did.
func TestErrKeepsTheReadersCause(t *testing.T) {
	t.Parallel()
	c, a := connect(t, resumeAndLoad, nil, newRecorder())
	go func() { _, _ = a.conn.Write([]byte(strings.Repeat("x", maxReadLine+1))) }()
	select {
	case <-c.Done():
	case <-time.After(wait):
		t.Fatalf("the connection did not end within %s of an oversized line", wait)
	}
	if err := c.Err(); errors.Is(err, errConnEnded) || !strings.Contains(err.Error(), "token too long") {
		t.Fatalf("Err = %v, want the reader's own cause", err)
	}
}
