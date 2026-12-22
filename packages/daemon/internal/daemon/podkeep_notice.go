package daemon

// podkeep_notice.go holds the words of the controller's pod-wait-held notice of a round something
// holds back: how the notice opens (podWaitLead), what it says the pod was made without or before
// (podMadeList), and what it says of each holder, a decline on record (podWaitDeclinedRoundWords,
// declinedHold), the hold of a pause that has ended (podWaitPauseHeldWords) and the project's
// round limits (podWaitLimitHeldWords).

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// podWaitDeclinedRoundWords is what the controller is told of waiters, the waits on pod of issue,
// while the decline on record holds back the update round the walk opens once the decline ends
// (tellWaitHeld): who waits and why (podWaitLead), what the read of the workspace found, or that
// the last read failed (workflow.IdleHoldUnownedWorkspaceUnread), and what ends the wait. A claim of
// the issue records a process in the pod or waits on it, so the walk owns the pod, and the
// project's controller can ask for that round now (requestPodUpdate). The words of a start's own
// wait where no claim records the pod are the outbox's (podWaitDeclinedWords). The controller agent
// reads it in its session and people read it in its history, so it follows ASD-STE100.
func podWaitDeclinedRoundWords(issue, pod string, waiters []podWaiter, hold workflow.IdleHold) string {
	lead := podWaitLead(issue, pod, waiters)
	if hold == workflow.IdleHoldUnownedWorkspaceNoReader {
		return fmt.Sprintf("%s "+
			"No path in the pod can read its workspace, so the daemon cannot show that the workspace holds nothing that no branch or tag on origin holds. "+
			"The daemon keeps the pod and opens no update round of it while that read stands. "+
			"The workspace-no-reader notice of this pod says what the read found. Follow the steps of that notice. %s",
			lead, noReaderRules)
	}
	found := "The last read of its workspace that did not fail found work that no branch or tag on origin holds."
	ends := fmt.Sprintf("The wait ends when a role of %s starts or runs a turn, or when the pod goes. Have a role push that work first.", issue)
	if hold == workflow.IdleHoldUnownedWorkspaceUnread {
		found = "The last read of its workspace failed."
		ends = fmt.Sprintf("The wait ends one hour after that read, when a role of %s starts or runs a turn, or when the pod goes.", issue)
	}
	return fmt.Sprintf("%s %s "+
		"The daemon keeps the pod and opens no update round of it while that read stands. %s "+
		"Then the daemon opens the update round of the pod. The round asks each role to push, and replaces the pod only if its read finds no such work. "+
		"You can also ask for an update round of the pod now. You are told this once.",
		lead, found, ends)
}

func declinedRoundFault(issue, pod string, operator record.ControllerNotice, waiter podWaiter, decline pods.IdleDecline, now time.Time) record.OperatorFault {
	declinedAt := decline.At.UTC().Format(time.RFC3339Nano)
	operator.Role = waiter.role
	lead := podWaitLead(issue, pod, []podWaiter{waiter})
	var outcome, retry, action string
	switch declinedHold(decline) {
	case workflow.IdleHoldUnownedWorkspaceNoReader:
		outcome = "No path in the pod could read its workspace."
		action = "Restore the workspace reader. Check the pod-release records before you ask for consent. " +
			"Record consent only after a person confirms the release of this pod. " + noReaderRules
	case workflow.IdleHoldUnownedWorkspaceUnread:
		outcome = "The last read of its workspace failed."
		retry = "The daemon can open another round an hour after the failed read. A role start, a turn, or a pod change can end the wait sooner."
		action = "Restore the workspace reader if the next daemon read still fails. Do not treat a failed read as a clean workspace."
	default:
		outcome = "The last successful read found work that no branch or tag on origin holds."
		retry = "The wait ends when a role starts or runs a turn or the pod goes."
		action = "Preserve the work before you request another update round. " + noReaderCarryWork
	}
	operator.Reason = fmt.Sprintf("%s The waiting claim uses slot %s. The decline recorded at %s blocks update round %s. The daemon keeps the pod. %s",
		lead, waiter.slot, declinedAt, supervise.PodRound(pod), outcome)
	if retry != "" {
		operator.Reason += " " + retry
	}
	operator.Reason += " " + action
	if decline.Work && decline.Reason == pods.DeclineWorkspaceNoReader {
		operator.Reason += " No path could read the workspace on the later check. Do not request release consent while known unpushed work remains."
	}
	return record.OperatorFault{
		Kind: "update-workspace-declined", Issue: issue,
		Dedupe:   "update-workspace-declined/" + issue + "/" + pod + "/" + decline.Reason + "/" + declinedAt + "/" + string(waiter.role) + "/" + string(waiter.slot),
		Evidence: operator, OpenedAt: now,
	}
}

// podWaitLead is how a pod-wait-held notice opens (tellWaitOnce): who waits on pod, the pod of
// issue, and why. The waits whose start the pod's update round lets go "cannot start". The waits
// that are a task or a message held for a review role whose process runs in the pod
// (podWaiter.held) run in the pod, and the daemon holds what is sent to them there. Then what the
// pod was made without or before (podMadeList). Each wait is named by its role, and by its agent
// where one role waits in both ways, as two agents of one role can (`critic` held in the pod while
// `critic-2` waits to start), so the two sentences name different things. It follows ASD-STE100.
func podWaitLead(issue, pod string, waiters []podWaiter) string {
	both := func(w podWaiter) bool {
		return slices.ContainsFunc(waiters, func(other podWaiter) bool { return other.role == w.role && other.held != w.held })
	}
	var starting, held []string
	for _, w := range waiters {
		name := string(w.role)
		if both(w) {
			name = fmt.Sprintf("%s of the agent %s", w.role, w.slot)
		}
		into := &starting
		if w.held {
			into = &held
		}
		if !slices.Contains(*into, name) {
			*into = append(*into, name)
		}
	}
	var lead []string
	if len(starting) > 0 {
		lead = append(lead, fmt.Sprintf("%s of %s cannot start.", strings.Join(starting, ", "), issue))
	}
	switch len(held) {
	case 0:
	case 1:
		lead = append(lead, fmt.Sprintf("%s of %s runs in the pod %s, but the daemon holds each new task and message for it there.", held[0], issue, pod))
	default:
		lead = append(lead, fmt.Sprintf("%s of %s run in the pod %s, but the daemon holds each new task and message for them there.", strings.Join(held, ", "), issue, pod))
	}
	lead = append(lead, fmt.Sprintf("The pod %s of %s was made %s.", pod, issue, podMadeList(waiters)))
	return strings.Join(lead, " ")
}

// declinedHold is the hold podWaitDeclinedWords and podWaitDeclinedRoundWords word a wait by, for declined, the decline of the
// pod on record that holds the wait's round back: a read that failed
// (pods.DeclineWorkspaceUnread) is workflow.IdleHoldUnownedWorkspaceUnread, and a read that found
// work that origin does not hold is workflow.IdleHoldUnownedUnpushedWork. A pod no path can read
// with no known work uses workflow.IdleHoldUnownedWorkspaceNoReader and its recovery procedure.
func declinedHold(declined pods.IdleDecline) workflow.IdleHold {
	if declined.Reason == pods.DeclineWorkspaceNoReader && !declined.Work {
		return workflow.IdleHoldUnownedWorkspaceNoReader
	}
	if declined.Reason == pods.DeclineWorkspaceUnread {
		return workflow.IdleHoldUnownedWorkspaceUnread
	}
	return workflow.IdleHoldUnownedUnpushedWork
}

// podMadeList is how a pod-wait-held notice says the pod was made, from what the pod lacks of each
// of waiters, as podMade says it of the wait of one start: "without " the names of each wait whose
// claim's slot the pod lacks (runtime.PodLack.Names); "before the deployment defined " the role of
// each wait whose role alone of those two names the pod lacks, where the wait runs in its role's
// own slot or a reading that asked the plan judged its role (podWaiter.unasked is false); "before
// it could prepare the recorded review commits of " the role of each wait for those commits
// (podWaiter.reviewCommits); and, where the runtime read no lack of a wait (unownedPodWaiters), or
// read the role alone of a wait the zero reading judged in a slot of another name
// (podWaiter.unasked), whose role can be the plan's rather than the deployment's, "without a slot
// or a role this start needs", which names no cause the runtime or the reading did not read. Each
// is named once, the slots first, then the roles, then the review roles, then that, joined by ",
// and ", so the words name something of every wait and are never empty. Two names of slots are
// joined by "; ", since each holds commas of its own. Where the pod lacks the roles of the waits
// alone, the words name those roles, as podMade names one.
func podMadeList(waiters []podWaiter) string {
	var slotMissing []string
	var roleOnly, reviews []claim.Role
	unnamed := false
	for _, w := range waiters {
		if w.reviewCommits {
			if !slices.Contains(reviews, w.role) {
				reviews = append(reviews, w.role)
			}
			continue
		}
		switch {
		case w.lack.Slot:
			if names := w.lack.Names(w.slot, w.role); !slices.Contains(slotMissing, names) {
				slotMissing = append(slotMissing, names)
			}
		case w.lack.Role && w.unasked:
			unnamed = true
		case w.lack.Role:
			if !slices.Contains(roleOnly, w.role) {
				roleOnly = append(roleOnly, w.role)
			}
		}
		unnamed = unnamed || !w.lack.Any()
	}
	var made []string
	if len(slotMissing) > 0 {
		made = append(made, "without "+strings.Join(slotMissing, "; "))
	}
	if len(roleOnly) > 0 {
		made = append(made, "before the deployment defined "+runtime.JoinRoles(roleOnly))
	}
	if len(reviews) > 0 {
		made = append(made, "before it could prepare the recorded review commits of "+runtime.JoinRoles(reviews))
	}
	if unnamed {
		made = append(made, "without a slot or a role this start needs")
	}
	return strings.Join(made, ", and ")
}

// podWaitPauseHeldWords is what the controller is told of waiters, the waits on pod of issue, while
// the hold of a pause that has ended keeps the pod (tellPauseHeldWait): who waits and why
// (podWaitLead), what holds the round back, and what ends the hold. The controller agent reads it
// in its session and people read it in its history, so it follows ASD-STE100.
func podWaitPauseHeldWords(issue, pod string, waiters []podWaiter) string {
	return fmt.Sprintf("%s Only the update round of the pod ends this wait. "+
		"The pause of the project ended, but its hold of the pod stands, because no role of the pod has become ready in it since then. "+
		"While the hold stands, the daemon does not open or continue the update round of the pod. "+
		"The hold ends when a role that the pod has becomes ready in the pod, for example after `legion claims resume`, or when the pod is deleted. "+
		"Then the daemon opens or continues the update round. The round asks each role to push, and replaces the pod only if its read finds no work that origin does not hold. "+
		"You are told this once.",
		podWaitLead(issue, pod, waiters))
}

// podWaitLimitHeldWords is what the controller is told of waiters, the waits on pod of issue, while
// limit, set to number, holds back the update round of the pod (tellLimitHeldWait): who waits and
// why (podWaitLead), what holds the round back, and what ends the wait. The controller agent reads
// it in its session and people read it in its history, so it follows ASD-STE100.
func podWaitLimitHeldWords(issue, pod string, waiters []podWaiter, limit podUpdateLimit, number int) string {
	return fmt.Sprintf("%s Only the update round of the pod ends this wait. "+
		"The project's %s (%d) holds back that round now. The daemon opens the round at a later sweep, when the limit lets it. "+
		"The round asks each role to push, and replaces the pod only if its read finds no work that origin does not hold. "+
		"You are told this once.",
		podWaitLead(issue, pod, waiters), limit, number)
}
