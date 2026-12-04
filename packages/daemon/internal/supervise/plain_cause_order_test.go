package supervise

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// Where the plain sentence of a death stands in the role's next task (dispatch://INFRA-1117 R9,
// Verification checks k19 and k20): always before the runtime's own detail. Where the death cut the
// task's turn off, the task opens with the relaunch note, whose cause holds the plain sentence and
// then the runtime's detail, and the table test
// TestPlainCauseADeathForMemoryOrDiskIsToldInTheRolesNextTaskBeforeTheRuntimesDetail holds that
// for each cause the daemon tells in plain words. This test walks the other way a task opens, for
// each of those causes: the death of a ready role holding its task that no turn has confirmed yet.
// That task opens with the relaunch note too: its cause holds the plain sentence before the
// runtime's detail, it states the death's kind (death), whose disk eviction its reader's prompt
// gives the guidance of, and it states no turn (no in_turn), where an earlier release's note said the role was in
// no turn after the runtime's detail. TestPlainCauseADeathWithATaskNoTurnConfirmedIsToldInTheNextTask
// holds the whole note of that walk for one cause; this test holds its order for each.
func TestPlainCauseTheCauseSentenceStandsBeforeTheRuntimesDetailWhereverTheTaskOpens(t *testing.T) {
	const detail = "pod legion-legion-legion-208 (uid uid-pod-1) Failed: container roles terminated (Error, exit code 137)"
	for _, cause := range []struct {
		name  string
		cause runtime.DeathCause
		lead  string
	}{
		{
			name:  "the roles container killed for memory",
			cause: runtime.DeathCause{Kind: runtime.DeathMemoryLimit, Limit: 19 << 30},
			lead:  "the pod's roles container, which runs every role of this issue, was killed because it used more than its 19 GiB memory limit.",
		},
		{
			name: "a node-pressure eviction of the pod's own memory use",
			cause: runtime.DeathCause{Kind: runtime.DeathMemoryRequest, Container: runtime.IssuePodContainer,
				Use: 9437188 << 10, Request: 8 << 30},
			lead: "the kubelet evicted the pod for node memory pressure because its roles container was using 9 GiB, more than its 8 GiB memory request.",
		},
		{
			name: "a node-pressure eviction of the pod's own disk use over its request",
			cause: runtime.DeathCause{Kind: runtime.DeathDiskRequest, Container: runtime.IssuePodContainer,
				Use: 7 << 30, Request: 6 << 30},
			lead: "the kubelet evicted the pod for node disk pressure because its roles container was using 7 GiB of its own disk, " +
				"outside $TMPDIR, more than its 6 GiB ephemeral storage request.",
		},
		{
			name:  "an eviction for the pod's own disk",
			cause: runtime.DeathCause{Kind: runtime.DeathDiskLimit, Limit: 10 << 30},
			lead:  "the kubelet evicted the pod because its container's own disk, outside $TMPDIR, passed its 10 GiB limit.",
		},
	} {
		t.Run(cause.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
			h.must(RuntimeObservation{Observation: runtime.Observation{
				Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(), Detail: detail, Cause: cause.cause,
				OutOfMemory: cause.cause.Kind == runtime.DeathMemoryLimit,
			}})
			h.relaunched()

			prompts := h.wantPrompts(2)
			task := prompts[len(prompts)-1].Message
			ended := h.claim().EndedWork
			if note := h.relaunchNote(ended, true); !strings.HasPrefix(task, note) {
				t.Fatalf("the relaunched role's task is %q, want it to open with the relaunch note %q", task, note)
			}
			if !strings.HasPrefix(ended.Cause, cause.lead+" The runtime's detail: ") {
				t.Errorf("the relaunch note's cause is %q, want it to open with %q and then the runtime's detail", ended.Cause, cause.lead)
			}
			wantSays(t, task, "\ndeath: "+string(cause.cause.Kind)+"\n")
			if cause.cause.Kind == runtime.DeathDiskLimit || cause.cause.Kind == runtime.DeathDiskRequest {
				wantSays(t, task, "\nlarge_files: "+texts.LargeFilesUnderTmpdir+"\n")
			} else {
				wantSaysNot(t, task, "large_files")
			}
			wantSaysNot(t, task, "in_turn", "Keep large files")
		})
	}
}
