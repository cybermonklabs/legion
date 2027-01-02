package supervise

import (
	"testing"
)

const endTaskText = "carry the phase on"

func TestEveryEndOfASessionKeepsOrRetiresThePhaseTaskByWhoEndsIt(t *testing.T) {
	t.Parallel()
	_ = func(h *harness) { h.must(RequestStop{Claim: h.token, By: AskedByOperator}) }
	_ = func(h *harness) { h.exit() }
	_ = func(h *harness) { h.must(RequestTreeClose{Claim: h.token}) }
	_ = func(h *harness) { h.must(RequestEnd{Claim: h.token, Reason: "the issue moved to backlog"}) }
	for _, row := range []struct {
		name string
		end  func(t *testing.T) (*harness, string)
		kept bool
	}{
		{name: "a worker's stop", kept: true},
		{name: "a worker's exit", kept: true},
		{name: "the close of a worker's issue", kept: true},
		{name: "the close of a worker's tree", kept: true},
		{name: "the spawn's retire of a claim it did not launch", kept: true},
		{name: "the root's stop"},
		{name: "the root's exit"},
		{name: "the close of the root's tree", kept: true},
		{name: "the operator's close of the root", kept: true},
		{name: "the daemon's end of a worker"},
		{name: "the daemon's end of the root"},
		{name: "the daemon's end over a process a report found gone", kept: true},
		{name: "a relaunch the tree's lifecycle refuses"},
		{name: "a start whose work the issue left"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h, _ := row.end(t)

			want := func(when string) {
				t.Helper()
				switch {
				}
			}
			h.wantState(StateQueued)
			want("after the end")
			h.restart()
			_ = h.handle(RequestAskedRetry{Claim: h.token, By: AskedByOperator})
			want("after a restart and the retry that follows it")
		})
	}
}
