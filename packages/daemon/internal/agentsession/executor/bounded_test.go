//go:build linux

package executor

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
	if _, err := r.e.Reconcile(testwait.Context(t), command.Reconcile{Session: r.sid, Epoch: r.epoch + 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.e.Reconcile(testwait.Context(t), command.Reconcile{Session: r.sid, Epoch: r.epoch}); err == nil {
		t.Fatal("after the session was forgotten, an older epoch's Reconcile was not refused")
	}
}
