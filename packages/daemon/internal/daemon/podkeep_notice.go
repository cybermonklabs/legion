package daemon

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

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

func declinedHold(declined pods.IdleDecline) workflow.IdleHold {
	if declined.Reason == pods.DeclineWorkspaceNoReader && !declined.Work {
		return workflow.IdleHoldUnownedWorkspaceNoReader
	}
	if declined.Reason == pods.DeclineWorkspaceUnread {
		return workflow.IdleHoldUnownedWorkspaceUnread
	}
	return workflow.IdleHoldUnownedUnpushedWork
}

func podMadeList(waiters []podWaiter) string {
	var slotMissing []string
	var roleOnly, reviews []claim.Role
	var checkouts []string
	unnamed := false
	for _, w := range waiters {
		if w.checkout != "" {
			if !slices.Contains(checkouts, w.checkout) {
				checkouts = append(checkouts, w.checkout)
			}
			continue
		}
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
		made = append(made, "before the issue's plan named "+runtime.JoinRoles(roleOnly))
	}
	if len(reviews) > 0 {
		made = append(made, "before it could prepare the recorded review commits of "+runtime.JoinRoles(reviews))
	}
	if len(checkouts) > 0 {
		made = append(made, "as a clone of another repository than a waiting checkout names ("+strings.Join(checkouts, "; ")+")")
	}
	if unnamed {
		made = append(made, "without a slot or a role this start needs")
	}
	return strings.Join(made, ", and ")
}

func podWaitPauseHeldWords(issue, pod string, waiters []podWaiter) string {
	return fmt.Sprintf("%s Only the update round of the pod ends this wait. "+
		"The pause of the project ended, but its hold of the pod stands, because no role of the pod has become ready in it since then. "+
		"While the hold stands, the daemon does not open or continue the update round of the pod. "+
		"The hold ends when a role that the pod has becomes ready in the pod, for example after `legion claims resume`, or when the pod is deleted. "+
		"Then the daemon opens or continues the update round. The round asks each role to push, and replaces the pod only if its read finds no work that origin does not hold. "+
		"You are told this once.",
		podWaitLead(issue, pod, waiters))
}

func podWaitLimitHeldWords(issue, pod string, waiters []podWaiter, limit podUpdateLimit, number int) string {
	return fmt.Sprintf("%s Only the update round of the pod ends this wait. "+
		"The project's %s (%d) holds back that round now. The daemon opens the round at a later sweep, when the limit lets it. "+
		"The round asks each role to push, and replaces the pod only if its read finds no work that origin does not hold. "+
		"You are told this once.",
		podWaitLead(issue, pod, waiters), limit, number)
}
