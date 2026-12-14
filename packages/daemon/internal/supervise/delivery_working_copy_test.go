package supervise

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A task delivery changes no working copy: the send asks the runtime for nothing, and the prompt
// is the whole send. A task whose working copy its role must make or start at the issue's branch
// opens with the command the role runs for it, `legion working-copy`, which the delivery itself
// never runs.
func TestATaskDeliveryAsksTheRuntimeForNothingButThePrompt(t *testing.T) {
	const task = "implement the change"
	for _, tc := range []struct {
		name    string
		deliver RequestDeliver
		// opens is the command the prompt opens with, "" for none.
		opens string
	}{
		{
			name:    "a phase task of the issue's own working copy",
			deliver: RequestDeliver{Claim: testToken, Task: task, Phase: phase.Implementing, Generation: 5},
		},
		{
			name:    "a phase task of a task's own working copy",
			deliver: RequestDeliver{Claim: testToken, Task: task, Phase: phase.Implementing, Generation: 5, Branch: "legion/LEGION-209.b"},
			opens:   "`legion working-copy --branch legion/LEGION-209.b`",
		},
		{
			name:    "a next change's first task",
			deliver: RequestDeliver{Claim: testToken, Task: task, Phase: phase.Implementing, Generation: 6, StartAt: nextChangeAt},
			opens:   "`legion working-copy --branch legion/LEGION-209 --base main --merged-head " + nextChangeAt.MergedHead + "`",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			before := len(h.rt.Methods())

			h.must(tc.deliver)

			if asked := h.rt.Methods()[before:]; len(asked) != 0 {
				t.Fatalf("the delivery asked the runtime %v, want nothing: the prompt is the whole send", asked)
			}
			sent := h.wantPrompts(1)[0].Message
			if !strings.HasSuffix(sent, task) {
				t.Fatalf("sent %q, want the task at its end", sent)
			}
			if opening, _, _ := strings.Cut(sent, "\n"); tc.opens == "" && strings.Contains(sent, "legion working-copy") ||
				tc.opens != "" && !strings.Contains(opening, tc.opens) {
				t.Fatalf("sent %q, want its first line to name %q", sent, tc.opens)
			}
		})
	}
}
