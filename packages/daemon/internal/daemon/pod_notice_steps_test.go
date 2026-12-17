package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The pod notices send the issue's architect to nobody for an act it does itself: it asks for the
// pod's next update round with the `legion` tool's replace_pod, and after a person's `Done` that
// names the pod it records that confirmation with confirm_pod_release. A resume of a suspended role
// is still the controller's or the operator's, so a notice may send the architect to the controller
// for that alone. Each text below fails on the words that sent it to the controller for one of
// those two acts, or on an operator's command the architect cannot run; each must say what it does
// instead. Where no role can start in the pod to read it, the architect asks a person now, as the
// controller's own steps did.
func TestThePodNoticesSendTheArchitectToNoControllerForReplaceOrConfirm(t *testing.T) {
	t.Parallel()
	const issue, pod = "LEGION-208", "pod-a"
	work := runtime.WorkspaceWork{Head: "4c1b8e2a6f9d3047b5e1c8a2f6d940b3e7c5a128", Commits: []string{"4c1b8e2a6f9d3047b5e1c8a2f6d940b3e7c5a128"}, Count: 1}
	waiting := []supervise.Claim{{Token: mustClaimToken(t, issue, claim.RoleImplementer), Issue: issue, Role: claim.RoleImplementer}}
	for _, tc := range []struct {
		name, text string
		says, not  []string
	}{
		{name: "the_steps_where_a_role's_shim_refused_the_read", text: noReaderArchitectSteps(issue, pod, noReaderRefused),
			says: []string{"`confirm_pod_release`", "pod_uid " + pod, "Can't"},
			not:  []string{"tell the controller", "Do not confirm the release yourself", "Pod release answered"}},
		{name: "the_steps_where_the_read_asked_no_role's_shim", text: noReaderArchitectSteps(issue, pod, noReaderUnasked),
			says: []string{"ask the project's controller to resume one", "If no such role can start in this pod, ask a person now", "`confirm_pod_release`"},
			not:  []string{"tell the controller", "Do not confirm the release yourself"}},
		{name: "the_steps_where_the_decline_keeps_work", text: noReaderArchitectSteps(issue, pod, noReaderKeptWork),
			says: []string{"to push each commit to the branch of the working copy that holds it"},
			not:  []string{"tell the controller", "`confirm_pod_release`"}},
		{name: "the_keep_of_a_held_pod_a_launch_waits_on", text: waitingLaunchKept(issue, pod, waiting, work, nil),
			says: []string{"`replace_pod`"},
			not:  []string{"ask the project's controller to request another round"}},
		{name: "the_kept_notice_of_a_round", text: roundKeptMessage(issue, pod, podUpdateDrift, nil, work, nil),
			says: []string{"`replace_pod`"},
			not:  []string{"The project's controller can also ask for a round", "the daemon's or the controller's", "`legion claims resume`"}},
		{name: "the_kept_notice_of_an_idle_release", text: keptMessage(issue, pod, nil, work, nil),
			says: []string{"ask the project's controller to resume one"},
			not:  []string{"`legion claims resume`", "`legion claims retry`"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, want := range tc.says {
				if !strings.Contains(tc.text, want) {
					t.Errorf("the text %q does not say %q", tc.text, want)
				}
			}
			for _, refused := range tc.not {
				if strings.Contains(tc.text, refused) {
					t.Errorf("the text %q says %q", tc.text, refused)
				}
			}
		})
	}
}
