package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/pods"
)

// An earlier release's WakeTask (workflow/wake.go) told a role woken by a message sent to its
// session: "A message that Envoy or Dispatch stored for your session reaches you in this session.
// A direct Envoy message that Envoy refused reaches you when its sender sends it again."
// dispatch://INFRA-3360's R3 (approved v16) has the woken role's task say that "a message stored
// for the role's session reaches it when it runs …; a message that Envoy did not store does not
// reach it, and its sender must send it again", and INFRA-3686's Design keeps "the facts that …
// dispatch://INFRA-3360's R3 … put in `WakeTask`", while its R8 says "a fact or a step that it has
// the text give stays as a field". The role message wake keeps INFRA-2846 R7's facts as fields
// (sender_sends_again and the rest); the agent message wake must keep INFRA-3360 R3's.
func TestAnAgentMessageWakeGivesTheStoredAndRefusedFactsAsFields(t *testing.T) {
	t.Parallel()
	for _, stop := range []WakeStop{StoppedByRelease, StoppedByPause} {
		read := readTaskOf(t, WakeTask("LEGION-208", pods.WakeAgentMessage, "session-1", stop))
		var facts []string
		for key := range read.fields {
			switch key {
			case "kind", "issue", "wake", "session", "stopped_by":
			default:
				facts = append(facts, key)
			}
		}
		if len(facts) == 0 {
			t.Errorf("stopped_by %s: the agent message wake's record holds %v and no field for INFRA-3360 R3's facts "+
				"(a message Envoy stored reaches the session; a direct send Envoy refused does not, and its sender sends it again)",
				stop.word(), read.fields)
		}
	}
}

// An earlier release's WakeTask (workflow/wake.go) said a message kept for the role "reaches this
// session as an Envoy card that shows kept_at, possibly before this task, unless its hour ended
// before you came back". dispatch://INFRA-2846's R7 (approved v7, done, held by main) has the role
// message sentence say the card reaches the woken session "unless its hour ended before the session
// came back", and INFRA-3686's R8 says "a fact or a step that it has the text give stays as a
// field". kept_for is the hour, not that a kept copy whose hour ended does not reach the session,
// so the record must say that condition: expired_does_not_reach.
func TestARoleMessageWakeStatesAKeptCopyWhoseHourEndedDoesNotReachTheSessionAsAField(t *testing.T) {
	t.Parallel()
	read := readTaskOf(t, WakeTask("LEGION-208", pods.WakeRoleMessage, "legion-legion-legion-208-implementer", StoppedByPause))
	if got := read.fields["expired_does_not_reach"]; got != "true" {
		t.Errorf("the role_message wake's record holds %v, want expired_does_not_reach: true, which says that a kept message whose hour ended before the session came back does not reach it",
			read.fields)
	}
}
