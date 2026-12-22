package daemon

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

func declinedRoundFault(issue, pod string, waiter podWaiter, decline pods.IdleDecline, now time.Time) podFault {
	declinedAt := decline.At.UTC().Format(time.RFC3339Nano)
	waitAt := waiter.since.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
	operator := record.ControllerNotice{Kind: record.PodWaitHeldNotice, Role: waiter.role}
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
	legacy := "update-workspace-declined/" + issue + "/" + pod + "/" + decline.Reason + "/" + declinedAt + "/" + string(waiter.role) + "/" + string(waiter.slot)
	return podFault{
		OperatorFault: record.OperatorFault{
			Kind: "update-workspace-declined", Issue: issue, Dedupe: legacy + "/" + waitAt,
			Evidence: operator, OpenedAt: now,
		},
		legacyDedupe: legacy, beganAt: waiter.since,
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

// Known work outranks a later read that could not read it.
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
