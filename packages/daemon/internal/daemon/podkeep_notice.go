package daemon

import (
	"fmt"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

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
		made = append(made, "before the issue's plan named "+runtime.JoinRoles(roleOnly))
	}
	if len(reviews) > 0 {
		made = append(made, "before it could prepare the recorded review commits of "+runtime.JoinRoles(reviews))
	}
	if unnamed {
		made = append(made, "without a slot or a role this start needs")
	}
	return strings.Join(made, ", and ")
}

func podWaitLimitHeldWords(issue, pod string, waiters []podWaiter, limit podUpdateLimit, number int) string {
	return fmt.Sprintf("%s Only the update round of the pod ends this wait. "+
		"The project's %s (%d) holds back that round now. The daemon opens the round at a later sweep, when the limit lets it. "+
		"The round asks each role to save its own work before replacing the pod. "+
		"You are told this once.",
		podWaitLead(issue, pod, waiters), limit, number)
}
