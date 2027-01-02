package rolescenarios

import (
	"testing"
	"time"
)

func TestZZAHiddenMessagePushesAndWakesNobody(t *testing.T) {
	r := newRig(t)
	r.privateProjects("PRIV")
	a := r.agent("ses_a").holds()
	pushed := r.pushesTo(a)

	r.dispatches("event-0", issueEvent(t, "ACME", "public one"))
	if n := a.takes(pushed); n != 1 {
		t.Fatalf("UNKNOWN: %d pushes at the send of a public message, want 1", n)
	}
	for _, c := range a.reads() {
		a.receipt(c)
	}
	if n := r.inMailbox(); n != 0 {
		t.Fatalf("UNKNOWN: %d copies are left before the private one", n)
	}

	r.dispatches("event-1", issueEvent(t, "PRIV", "secret one"))
	if n := a.takes(pushed); n != 0 {
		t.Errorf("%d pushes at the send of the private message", n)
	}
	r.pass()
	if n := a.takes(pushed); n != 0 {
		t.Errorf("%d pushes at the pass after it", n)
	}

	r.clock.Pass(301 * time.Second)
	r.pass()
	if n := r.wakes(reviewer); n != 0 {
		t.Errorf("%d wakes for the silent holder at the pass", n)
	}
	r.dispatches("event-2", issueEvent(t, "PRIV", "secret two"))
	if n := r.wakes(reviewer); n != 0 {
		t.Errorf("%d wakes for the silent holder at the send of a private message", n)
	}
	r.dispatches("event-3", issueEvent(t, "ACME", "public two"))
	if n := r.wakes(reviewer); n != 1 && !t.Failed() {
		t.Errorf("UNKNOWN: %d wakes for the silent holder at the send of a public message, want 1", n)
	}
	if n := r.inMailbox(); n != 3 {
		t.Errorf("UNKNOWN: the mailbox holds %d copies, want 3", n)
	}
}
