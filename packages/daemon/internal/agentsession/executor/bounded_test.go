package executor

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/sessionlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// The executor keeps a session's state only while a command or a follower uses it: once its calls
// ended and their results are in the log it holds no entry for the session, and the session's next
// command reads the newest epoch again from the epoch file, so an older epoch is still refused.
// Control: an executor that keeps every session it served holds the entry after the call ended.
func TestTheExecutorForgetsASessionNoOneUses(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.run("short", "true")
	if res := r.result("short"); res.Status != "ok" {
		t.Fatalf("result %+v, want ok", res)
	}
	testwait.Eventually(t, "the executor to forget the session", func() bool {
		r.e.mu.Lock()
		defer r.e.mu.Unlock()
		return len(r.e.sessions) == 0
	})
	r.log.lease(t, r.sid, r.epoch+1)
	if _, err := r.e.Reconcile(testwait.Context(t), Reconcile{Session: r.sid, Epoch: r.epoch + 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.e.Reconcile(testwait.Context(t), Reconcile{Session: r.sid, Epoch: r.epoch}); err == nil {
		t.Fatal("after the session was forgotten, an older epoch's Reconcile was not refused")
	}
}

// The Directory drops the client of an executor no command used for its idle time, at the next
// lookup, and keeps one in use. Control: a Directory that keeps every client it built holds the
// idle executor's client after another lookup.
func TestTheDirectoryDropsAnIdleClient(t *testing.T) {
	t.Parallel()
	d := NewDirectory(func(_ context.Context, id string) (sessionlog.Executor, error) {
		return sessionlog.Executor{ID: id, URL: "http://127.0.0.1:1", Token: "tok"}, nil
	}, nil)
	d.idle = 50 * time.Millisecond
	for _, id := range []string{"retired", "busy"} {
		if _, err := d.Cached(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		time.Sleep(30 * time.Millisecond)
		if _, err := d.Cached(t.Context(), "busy"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Cached(t.Context(), "new"); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, kept := d.clients["retired"]; kept || d.clients["busy"] == nil || d.clients["new"] == nil {
		t.Fatalf("the Directory keeps %v; want busy and new, and not the idle retired", d.clients)
	}
}
