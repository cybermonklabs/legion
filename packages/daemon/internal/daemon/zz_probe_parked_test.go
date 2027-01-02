package daemon

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestZZProbeWithTheUnreadableParent(t *testing.T) {
	const gadgets = "implement orbit/gadgets"
	h := newRequestHarness(t, nil, true)
	h.installs.setFailing(errors.New("GitHub answered 502"), gadgets)
	h.client.mu.Lock()
	h.client.failing = map[string]error{"LEGION-3690": &dispatch.TransientError{Err: errors.New("Dispatch answered 502")}}
	h.client.mu.Unlock()
	h.client.show(issue("LEGION-3691", "orbit/gadgets", "todo", true, "LEGION-3690", 1))
	h.w.wakeIssueReconcile("LEGION-3691")
	h.runReconciling(t, 2*time.Hour)
	t.Logf("PROBE unreadable parent: %d reads in two hours", h.installs.reads(gadgets))
	h.client.show(issue("LEGION-3689", "orbit/gadgets", "todo", true, "", 1))
	h.w.wakeIssueReconcile("LEGION-3689")
	h.runReconciling(t, 0)
	t.Logf("PROBE unreadable parent: %d reads after the wake of the other issue", h.installs.reads(gadgets))
	h.runReconciling(t, 2*time.Hour)
	t.Logf("PROBE unreadable parent: %d reads two hours later", h.installs.reads(gadgets))
}

func TestZZProbeAlone(t *testing.T) {
	const gadgets = "implement orbit/gadgets"
	h := newRequestHarness(t, nil, true)
	h.installs.setFailing(errors.New("GitHub answered 502"), gadgets)
	h.client.show(issue("LEGION-3689", "orbit/gadgets", "todo", true, "", 1))
	h.w.wakeIssueReconcile("LEGION-3689")
	h.runReconciling(t, 0)
	t.Logf("PROBE alone: %d reads after the wake", h.installs.reads(gadgets))
	h.runReconciling(t, 2*time.Hour)
	before := h.installs.reads(gadgets)
	h.client.show(issue("LEGION-3692", "orbit/gadgets", "todo", true, "", 1))
	h.w.wakeIssueReconcile("LEGION-3692")
	h.runReconciling(t, 0)
	t.Logf("PROBE alone: %d reads in two hours, %d after the wake of another issue on the parked repository", before, h.installs.reads(gadgets))
}
