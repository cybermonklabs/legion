package acpclient

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
)

const chunk = `{"sessionId":"ses-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":%q}}}`

// Load, Resume, a Prompt that fails and a Steer while no turn runs each return after the handler had the updates that came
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
		{"a Steer while no turn runs", legionacp.MethodSteering, false, func(t *testing.T, c *Conn) error {
			s := &Session{c: c, id: "ses-1"}
			if err := s.Steer(t.Context(), []acp.ContentBlock{acp.TextBlock("go")}, nil); !errors.Is(err, ErrIdle) {
				return fmt.Errorf("Steer = %w, want ErrIdle", err)
			}
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newRecorder()
			h.holdAt(1)
			c, a := connect(t, resumeAndLoad, steeringMeta(t), h)
			done := make(chan error, 1)
			go func() { done <- tc.call(t, c) }()
			m := a.next(tc.method)
			a.update(fmt.Sprintf(chunk, "one"))
			a.update(fmt.Sprintf(chunk, "two"))
			if tc.fails {
				a.replyError(m.ID, -32603, "Internal error", `{"errorKind":"overloaded"}`)
			} else {
				a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"outcome":"promptRequired"}}`, string(*m.ID)))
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

// Prompt also waits for an extension notification that came before its answer.
func TestAnAnswerWaitsForTheNotificationsBeforeIt(t *testing.T) {
	t.Parallel()
	h, held := newRecorder(), make(chan struct{})
	h.extension = func(string, json.RawMessage) (any, *acp.RequestError) { <-held; return nil, nil }
	c, a := connect(t, resumeAndLoad, nil, h)
	s := newSession(t, c, a, "ses-1", "")
	done := make(chan error, 1)
	go func() {
		_, err := s.Prompt(t.Context(), acp.PromptRequest{Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
		done <- err
	}()
	m := a.next(acp.AgentMethodSessionPrompt)
	a.send(`{"jsonrpc":"2.0","method":"_omp/turn/end","params":{"sessionId":"ses-1"}}`)
	a.reply(m.ID, acp.PromptResponse{StopReason: acp.StopReasonEndTurn})
	select {
	case err := <-done:
		t.Fatalf("Prompt returned (%v) while the handler still had the notification", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(held)
	if err := <-done; err != nil {
		t.Fatalf("Prompt = %v", err)
	}
}

// After ErrBacklog the handler gets what the queue held and nothing later, so it never sees a gap.
//
// The gap needs three things to be visible, and all three are made here. The agent's updates come
// in one write, so the reader holds the ones after the update that did not fit in a buffer of its
// own, where closing the connection cannot take them back. The handler is let go the moment the
// queue turns an update away, which is while a reader that went on still holds those later ones.
// And it is let go then rather than when the connection ends, because the connection ends only
// once the reader has stopped: a test that waits for that waits until there is nothing left to
// see. A test that writes the updates one at a time can see no gap either, whatever the reader
// does, because the end of the connection stops the writer.
func TestBacklogLeavesNoGap(t *testing.T) {
	t.Parallel()
	h := newRecorder()
	h.holdAt(1)
	c, a := connect(t, resumeAndLoad, nil, h)
	go func() {
		// The handler is let go on the connection's first cause, which is ErrBacklog the moment
		// the queue turns an update away. setErr tells this condition, so nothing here sleeps.
		c.mu.Lock()
		for c.err == nil {
			c.cond.Wait()
		}
		c.mu.Unlock()
		h.release()
	}()

	const surplus = 20000
	go func() {
		var lines strings.Builder
		for i := range backlogSize + surplus {
			fmt.Fprintf(&lines, `{"jsonrpc":"2.0","method":"session/update","params":`+chunk+"}\n", fmt.Sprint(i))
		}
		// The write ends when the client closes the connection, which is what this test is about.
		_, _ = a.conn.Write([]byte(lines.String()))
	}()

	select {
	case <-c.Done():
	case <-time.After(wait):
		h.release()
		t.Fatalf("the connection did not end within %s", wait)
	}
	h.release()
	h.awaitUpdates(t, backlogSize)
	if !errors.Is(c.Err(), ErrBacklog) {
		t.Fatalf("Err = %v, want ErrBacklog", c.Err())
	}
	// Everything the reader took before it stopped is delivered once the counts meet. After the
	// connection ended, split has returned and takes nothing more, so this needs no clock.
	awaitDrained(t, c, h)

	got := h.all()
	if len(got) < backlogSize {
		t.Fatalf("the handler had %d updates, want at least the %d the queue holds", len(got), backlogSize)
	}
	for i, u := range got {
		if want := fmt.Sprintf(`"text":"%d"`, i); !strings.Contains(string(u.Raw), want) {
			t.Fatalf("update %d is %s, want %s: the handler saw a gap, so an update was dropped without ErrBacklog",
				i, u.Raw, want)
		}
	}
	// The handler can have one more than the queue holds: the update it is held on came out of
	// the queue before the rest arrived, which freed that slot for one more.
	if len(got) > backlogSize+1 {
		t.Errorf("the handler had %d updates, want the %d the queue held, and nothing the reader took after that",
			len(got), backlogSize)
	}
}

// The reader's cause is kept before the pipe to the SDK ends, because the SDK's end sets a cause
// of its own where none stands. Which of the two names the cause first is a race on a live
// connection, and no test can make the SDK's end win on purpose, so the order is held here
// instead: the test holds the lock that keeping a cause needs, and a split that ends the pipe
// first is then seen to end it, on every run.
func TestTheReadersCauseIsKeptBeforeThePipeEnds(t *testing.T) {
	t.Parallel()
	c := &Conn{queue: make(chan notification, 1)}
	c.cond = sync.NewCond(&c.mu)
	toSDK, fromSplit := io.Pipe()

	c.mu.Lock()
	go c.split(strings.NewReader(strings.Repeat("x", maxReadLine+1)), fromSplit)
	ended := make(chan error, 1)
	go func() {
		_, err := toSDK.Read(make([]byte, 1))
		ended <- err
	}()
	select {
	case err := <-ended:
		c.mu.Unlock()
		t.Fatalf("the pipe ended (%v) before the reader's cause was kept", err)
	case <-time.After(time.Second):
	}
	c.mu.Unlock()

	select {
	case err := <-ended:
		if !errors.Is(err, bufio.ErrTooLong) {
			t.Errorf("the pipe ended with %v, want the reader's own cause", err)
		}
	case <-time.After(wait):
		t.Fatalf("the pipe did not end within %s", wait)
	}
	if err := c.Err(); !errors.Is(err, bufio.ErrTooLong) {
		t.Errorf("Err = %v, want the reader's own cause", err)
	}
}

// Err names why reading the agent ended, and not only that it did. The second case is the
// control: an ordinary end has no cause of its own and reads as the connection's end, so a check
// that cannot tell the two apart fails here.
func TestErrKeepsTheReadersCause(t *testing.T) {
	t.Parallel()

	t.Run("a line the reader cannot take", func(t *testing.T) {
		t.Parallel()
		c, a := connect(t, resumeAndLoad, nil, newRecorder())
		go func() { _, _ = a.conn.Write([]byte(strings.Repeat("x", maxReadLine+1))) }()
		select {
		case <-c.Done():
		case <-time.After(wait):
			t.Fatalf("the connection did not end within %s of an oversized line", wait)
		}
		err := c.Err()
		if !errors.Is(err, bufio.ErrTooLong) {
			t.Fatalf("Err = %v, want the reader's own cause (%v)", err, bufio.ErrTooLong)
		}
		if errors.Is(err, errConnEnded) {
			t.Fatalf("Err = %v, and the connection's own end took the place of the reader's cause", err)
		}
	})

	t.Run("the agent's own exit, which is the control", func(t *testing.T) {
		t.Parallel()
		c, a := connect(t, resumeAndLoad, nil, newRecorder())
		_ = a.conn.Close()
		select {
		case <-c.Done():
		case <-time.After(wait):
			t.Fatalf("the connection did not end within %s of the agent's exit", wait)
		}
		err := c.Err()
		if !errors.Is(err, errConnEnded) {
			t.Fatalf("Err = %v after an ordinary end, want the connection's own end", err)
		}
		if errors.Is(err, bufio.ErrTooLong) {
			t.Fatalf("Err = %v after an ordinary end, so the case above proves nothing", err)
		}
	})
}
