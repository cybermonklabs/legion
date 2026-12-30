package acpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

// timeline is a Handler that keeps what it was given in one list. It stays in its first update
// until release closes.
type timeline struct {
	*recorder
	inFirst, release chan struct{}
	came             chan struct{}

	mu      sync.Mutex
	given   []string
	running int
	overlap bool
	stopped error // what Extension's last ctx said
}

func (h *timeline) call(what string) (leave func(), place int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.given = append(h.given, what)
	h.running++
	h.overlap = h.overlap || h.running > 1
	return func() {
		h.mu.Lock()
		h.running--
		h.mu.Unlock()
		h.came <- struct{}{}
	}, len(h.given)
}

func (h *timeline) Update(u Update) {
	leave, place := h.call(u.Kind)
	defer leave()
	if place == 1 {
		close(h.inFirst)
		<-h.release
	}
}

func (h *timeline) Extension(ctx context.Context, method string, _ json.RawMessage) (any, *acp.RequestError) {
	leave, _ := h.call(method)
	defer leave()
	h.mu.Lock()
	h.stopped = ctx.Err()
	h.mu.Unlock()
	return nil, nil
}

func (h *timeline) seen() ([]string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.given), h.overlap
}

// What the agent sent before the connection ended still reaches the handler, with a ctx that it
// can work in: the end of a turn is often the last thing that an agent sends.
func TestANotificationBeforeTheEndIsStillGiven(t *testing.T) {
	t.Parallel()
	h := &timeline{recorder: newRecorder(), inFirst: make(chan struct{}), release: make(chan struct{}), came: make(chan struct{}, 16)}
	c, a := connect(t, resumeAndLoad, nil, h)
	a.update(fmt.Sprintf(chunk, "one"))
	a.send(`{"jsonrpc":"2.0","method":"_omp/turn/end","params":{"sessionId":"ses-1","turnId":"t1"}}`)
	_ = a.conn.Close()
	select {
	case <-c.Done():
	case <-time.After(wait):
		t.Fatalf("Done did not close within %s of the agent's end", wait)
	}
	<-h.inFirst
	select {
	case <-c.Delivered():
		t.Error("Delivered closed while the handler was in the first of two notifications")
	default:
	}
	close(h.release)
	for range 2 {
		select {
		case <-h.came:
		case <-time.After(wait):
			given, _ := h.seen()
			t.Fatalf("the handler had only %v within %s", given, wait)
		}
	}
	select {
	case <-c.Delivered():
	case <-time.After(wait):
		t.Fatalf("Delivered did not close within %s of the last notification", wait)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if want := []string{"agent_message_chunk", "_omp/turn/end"}; !slices.Equal(h.given, want) || h.stopped != nil {
		t.Errorf("the handler was given %v with a ctx that says %v, want %v and a live one", h.given, h.stopped, want)
	}
}

// Updates and extension notifications reach the handler one at a time, in the order in which the
// agent sent them. The handler stays in the first update while the agent sends the rest of the
// turn and its end, as Oh My Pi's fork does for a turn that it started. A notification with a way
// of its own passes the updates before it.
func TestUpdatesAndExtensionNotificationsKeepTheirOrder(t *testing.T) {
	t.Parallel()
	h := &timeline{recorder: newRecorder(), inFirst: make(chan struct{}), release: make(chan struct{}), came: make(chan struct{}, 16)}
	c, a := connect(t, resumeAndLoad, nil, h)

	a.update(fmt.Sprintf(chunk, "one"))
	select {
	case <-h.inFirst:
	case <-time.After(wait):
		t.Fatalf("the handler did not get the first update within %s", wait)
	}
	a.update(fmt.Sprintf(chunk, "two"))
	a.send(`{"jsonrpc":"2.0","method":"_omp/turn/end","params":{"sessionId":"ses-1","turnId":"t1"}}`)
	a.update(`{"sessionId":"ses-1","update":{"sessionUpdate":"usage_update","used":1,"size":2}}`)

	// The client asks something and reads the answer, so it has read all that came before it.
	answered := make(chan error, 1)
	go func() {
		_, err := c.Call(t.Context(), "_probe/read", nil)
		answered <- err
	}()
	a.reply(a.next("_probe/read").ID, map[string]any{})
	select {
	case err := <-answered:
		if err != nil {
			t.Fatalf("Call = %v", err)
		}
	case <-time.After(wait):
		t.Fatalf("the answer waited %s for a handler that is held", wait)
	}
	close(h.release)

	for range 4 {
		select {
		case <-h.came:
		case <-time.After(wait):
			given, _ := h.seen()
			t.Fatalf("the handler had only %v within %s", given, wait)
		}
	}
	given, overlap := h.seen()
	if want := []string{"agent_message_chunk", "agent_message_chunk", "_omp/turn/end", "usage_update"}; !slices.Equal(given, want) {
		t.Errorf("the handler was given %v, want %v", given, want)
	}
	if overlap {
		t.Error("two calls of the handler ran at the same time")
	}
}
