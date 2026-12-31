package supervise

import (
	"strings"
	"testing"
)

func TestACommandProcessRefusesTypedTasksBeforeTheyAreStored(t *testing.T) {
	t.Parallel()
	for _, byCommand := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy control", true: "command process"}[byCommand], func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.m.deps.TaskByCommand = func(Claim) bool { return byCommand }
			err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, ID: "operator-task", Task: "These words must not become a prompt."})
			h.settle(h.m)
			if byCommand {
				if err == nil || !strings.Contains(err.Error(), "message") {
					t.Fatalf("typed task = %v, want message guidance", err)
				}
				if got := h.claim().Pending; got != nil {
					t.Fatalf("refused task was stored: %+v", got)
				}
				h.wantPrompts(0)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			h.wantPrompts(1)
		})
	}
}
