package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The pod notices send the issue's architect to nobody for an act it does itself: it asks for the
// pod's next update round with the `legion` tool's replace_pod, after a person's `Done` that names
// the pod it records that confirmation with confirm_pod_release, and where no role of the issue
// runs in the pod it resumes one with resume_agent. Each text below fails on the words that sent
// it to the controller for one of those three acts, or on an operator's command the architect
// cannot run; each must say what it does instead. Where no role can start in the pod to read it,
// the architect asks a person now, as the controller's own steps did.
func TestThePodNoticesSendTheArchitectToNoControllerForReplaceConfirmOrResume(t *testing.T) {
	t.Parallel()
	const issue, pod = "LEGION-208", "pod-a"
	work := runtime.WorkspaceWork{Head: "4c1b8e2a6f9d3047b5e1c8a2f6d940b3e7c5a128", Commits: []string{"4c1b8e2a6f9d3047b5e1c8a2f6d940b3e7c5a128"}, Count: 1}
	waiting := []supervise.Claim{{Token: mustClaimToken(t, issue, claim.RoleImplementer), Issue: issue, Role: claim.RoleImplementer}}
	toController := []string{"ask the project's controller", "`escalate`"}
	resumes := []string{"resume one yourself with the `legion` tool's `resume_agent`", "Give it issue " + issue + " and that role"}
	for _, tc := range []struct {
		name, text string
		says, not  []string
	}{
		{name: "the_steps_where_a_role's_shim_refused_the_read", text: noReaderArchitectSteps(issue, pod, noReaderRefused),
			says: []string{"`confirm_pod_release`", "pod_uid " + pod, "Can't"},
			not:  append([]string{"tell the controller", "Do not confirm the release yourself", "Pod release answered"}, toController...)},
		{name: "the_steps_where_the_read_asked_no_role's_shim", text: noReaderArchitectSteps(issue, pod, noReaderUnasked),
			says: append([]string{"If no such role can start in this pod, ask a person now", "`confirm_pod_release`"}, resumes...),
			not:  append([]string{"tell the controller", "Do not confirm the release yourself"}, toController...)},
		{name: "the_steps_where_the_decline_keeps_work", text: noReaderArchitectSteps(issue, pod, noReaderKeptWork),
			says: append([]string{"other than the reviewer, save the work. Tell that role: Save only your own work.", "Otherwise save your own work on a new recovery branch."}, resumes...),
			not:  append([]string{"tell the controller", "`confirm_pod_release`"}, toController...)},
		{name: "the_steps_where_a_stop_covers_kept_work", text: noReaderArchitectSteps(issue, pod, noReaderStopCoveredWork),
			says: append([]string{"other than the reviewer, save the work. Tell that role: Save only your own work.", "Otherwise save your own work on a new recovery branch."}, resumes...),
			not:  append([]string{"tell the controller", "`confirm_pod_release`", "to push each commit to the branch of the working copy that holds it"}, toController...)},
		{name: "the_keep_of_a_held_pod_a_launch_waits_on", text: waitingLaunchKept(issue, pod, waiting, work, nil),
			says: []string{"`replace_pod`"},
			not:  append([]string{"ask the project's controller to request another round"}, toController...)},
		{name: "the_kept_notice_of_a_round", text: roundKeptMessage(issue, pod, podUpdateDrift, nil, work, nil),
			says: append([]string{"`replace_pod`"}, resumes...),
			not:  append([]string{"The project's controller can also ask for a round", "the daemon's or the controller's", "`legion claims resume`"}, toController...)},
		{name: "the_kept_notice_of_an_idle_release", text: keptMessage(issue, pod, nil, work, nil),
			says: resumes,
			not:  append([]string{"`legion claims resume`", "`legion claims retry`"}, toController...)},
		{name: "the_wait_on_a_pod_the_hold_of_an_ended_pause_keeps", text: podWaitPauseHeldWords(issue, pod, []podWaiter{{role: claim.RoleImplementer}}),
			says: resumes,
			not:  append([]string{"`legion claims resume`"}, toController...)},
		{name: "the_wait_on_a_pod_a_decline_that_found_work_keeps", text: podWaitDeclinedWords(issue, pod, claim.RoleImplementer, "before the issue's plan named implementer", workflow.IdleHoldUnownedUnpushedWork, false),
			says: resumes,
			not:  append([]string{"`legion claims resume`"}, toController...)},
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
