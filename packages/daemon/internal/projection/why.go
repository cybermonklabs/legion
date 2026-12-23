// Package projection: this file holds the one rendered answer an issue that is not working now
// carries on its own view (api.Issue.Why) — the four states, the sentence of each fill they can
// be read from, and the list render they share. Project calls whyStates once the line and
// `blocked` are both in hand (project.go), and why_state_test.go beside it reads the answers off
// a projected state. The waiting line's own sentence is the file next to it
// (waiting_line_reason.go), which a member of the line carries here as well.
package projection

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func whyStates(state *api.State, own []record.Issue, running map[string]struct{}, stranded []supervise.Claim,
	rows map[string]blockers.Row, facts record.LineFacts,
) {
	stoppedAt := make(map[string]supervise.Claim, len(stranded))
	for _, stopped := range stranded {
		if named, known := stoppedAt[stopped.Issue]; known && named.Role != claim.RoleArchitect {
			continue
		}
		stoppedAt[stopped.Issue] = stopped
	}
	inLine := make(map[string]struct{}, len(state.Admission.Waiting))
	for _, key := range state.Admission.Waiting {
		inLine[key] = struct{}{}
	}
	blocked := make(map[string][]string, len(state.Admission.Blocked))
	for _, row := range state.Admission.Blocked {
		blocked[row.Issue] = row.BlockedBy
	}
	active := make(map[string]struct{}, len(state.Admission.Active))
	for _, key := range state.Admission.Active {
		active[key] = struct{}{}
	}
	cycles := make(map[string]string, len(facts.ChildWaits))
	for _, wait := range facts.ChildWaits {
		for _, child := range wait.Open {
			if child.Cycle != "" {
				cycles[child.Key] = child.Cycle
			}
		}
	}
	causes := make(map[string]record.HeldIssue, len(state.Admission.Held))
	for _, row := range state.Admission.Held {
		causes[row.Issue] = row
	}
	for _, issue := range own {
		view, projected := state.Issues[issue.Key]
		if !projected || !record.InWorkflow(issue) {
			continue
		}
		stopped, stoppedClaim := stoppedAt[issue.Key]
		_, waiting := inLine[issue.Key]
		_, held := blocked[issue.Key]
		var why *api.WhyView
		switch {
		case stoppedClaim:
			why = &api.WhyView{State: api.WhyClaimStopped, Reason: claimStoppedReason(issue, stopped)}
		case waiting:
			reason := view.WaitingLine.Reason
			if held {
				waitsOn := blockers.Holds(rows, issue)
				if len(waitsOn) == 0 {
					waitsOn = blocked[issue.Key]
				}
				if clause := linkReason(waitsOn); clause != "" {
					reason += " " + clause
				}
			}
			why = &api.WhyView{State: api.WhyWaiting, Reason: reason}
		case held:
			cycle := cycles[issue.Key]
			if cycle == "" {
				if reason, serves := heldReason(api.WhyBlocked, causes[issue.Key], facts.Gates); serves {
					why = &api.WhyView{State: api.WhyBlocked, Reason: reason}
					break
				}
			}
			links := blockers.Holds(rows, issue)
			why = &api.WhyView{State: api.WhyBlocked, Reason: blockedReason(cycle, facts.ChildWaits[issue.Key], links)}
		default:
			if _, placed := active[issue.Key]; placed {
				reason := nextChangeStartWaitReason(issue)
				if reason == "" {
					continue
				}
				why = &api.WhyView{State: api.WhyWaiting, Reason: reason}
				break
			}
			if atWorkInSlotlessPhase(issue, running, facts) {
				continue
			}
			cause := causes[issue.Key]
			if issue.Phase == phase.Verifying && !treeStopped(cause.Reason) {
				why = &api.WhyView{State: api.WhyWaiting, Reason: closeWaitReason(view.CloseWait)}
				break
			}
			reason, _ := heldReason(api.WhyUnlisted, cause, facts.Gates)
			why = &api.WhyView{State: api.WhyUnlisted, Reason: reason}
		}
		if why.Reason == "" {
			continue
		}
		view.Why = why
		state.Issues[issue.Key] = view
	}
}

func treeStopped(reason record.HeldReason) bool {
	return reason == record.HeldTreeParked || reason == record.HeldTreeClosed || reason == record.HeldRootMergeRead
}

func claimStoppedReason(issue record.Issue, stopped supervise.Claim) string {
	if stopped.Role == claim.RoleArchitect {
		return fmt.Sprintf("Its phase is %s and its tree's architect claim is stranded at %s, so nothing will wake it.",
			issue.Phase, stopped.State)
	}
	return fmt.Sprintf("Its phase is %s and its %s is stranded at %s, so nothing will wake it.",
		issue.Phase, api.ClaimNameInIssue(stopped.Role, stopped.Token), stopped.State)
}

func nextChangeStartWaitReason(issue record.Issue) string {
	start := issue.NextChangeStart
	if !record.OnNextChange(issue) || !start.Merged() ||
		(start.Base == "" && issue.DefaultBranch == "") || start.Head != "" {
		return ""
	}
	return fmt.Sprintf("Its next change's start at %s waits for the final head of #%d, the merge the change's branch starts from: "+
		"a head that the record names, or that a read of GitHub gives. The record names none.",
		claim.IssueBranch(issue.Key), start.Number)
}

func blockedReason(cycle string, wait record.ChildWait, links []string) string {
	if cycle != "" {
		return fmt.Sprintf("A blocked_by link holds it under %s, which stands above it in its own tree.", cycle)
	}
	if len(wait.Open) > 0 {
		open := make([]string, 0, len(wait.Open))
		for _, child := range wait.Open {
			open = append(open, child.Key)
		}
		children := fmt.Sprintf("Its own first phase waits for the open issues below it: %s.", englishIssues(open))
		if clause := linkReason(links); clause != "" {
			return children + " " + clause
		}
		return children
	}
	return linkReason(links)
}

func linkReason(waitsOn []string) string {
	switch len(waitsOn) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("It waits on %s, which is not done.", waitsOn[0])
	}
	return fmt.Sprintf("It waits on %s, which are not done.", englishIssues(waitsOn))
}

func atWorkInSlotlessPhase(issue record.Issue, running map[string]struct{}, facts record.LineFacts) bool {
	if issue.Phase == phase.Held || !facts.InSlotlessPhase(issue) {
		return false
	}
	_, runs := running[issue.Tree]
	return runs
}

var heldSentences = map[record.HeldReason]heldSentence{
	record.HeldRootMergeRead: {states: []api.WhyState{api.WhyBlocked, api.WhyUnlisted}, sentence: func(heldBy string) string {
		return "Its tree's root, " + heldBy + ", has a request for new work that waits for the daemon's read of its earlier merge, " +
			"and the daemon starts no issue of that tree until that read places the root, or, where Legion cannot tell whether that merge happened, until a person ends the wait."
	}},
	record.HeldTreeClosed: {states: []api.WhyState{api.WhyBlocked, api.WhyUnlisted}, sentence: func(heldBy string) string {
		return "Its tree is closed: " + heldBy + " has finished, or lingers after leaving the workflow, " +
			"or waits in the line for the promotion that opens its tree again, and the daemon starts no issue of that tree; " +
			"in the last case that root's promotion ends this hold."
	}},
	record.HeldTreeParked: {states: []api.WhyState{api.WhyBlocked, api.WhyUnlisted}, sentence: func(heldBy string) string {
		return "Its tree is parked: " + heldBy + " stands in backlog or icebox, " +
			"and the daemon starts no issue of that tree until that root is put back at todo."
	}},
	record.HeldLabelOff: {states: []api.WhyState{api.WhyBlocked, api.WhyUnlisted}, sentence: func(string) string {
		return "It is the root of its own tree and its record says the legion label is off, " +
			"so nothing hands it to the daemon."
	}},
	record.HeldAncestry: {states: []api.WhyState{api.WhyBlocked, api.WhyUnlisted}, sentence: func(heldBy string) string {
		return "Its Dispatch chain reaches live work above it: " + heldBy + ". " +
			"It stands as that tree's unreleased work."
	}},
	record.HeldRootAwaitingPerson: {states: []api.WhyState{api.WhyBlocked, api.WhyUnlisted}, sentence: func(heldBy string) string {
		return "Its tree's root, " + heldBy + ", has handed work to a person, " +
			"and the daemon starts no issue of that tree before that root resumes."
	}},
	record.HeldAwaitingChildren: {states: []api.WhyState{api.WhyBlocked, api.WhyUnlisted}, sentence: func(string) string {
		return "It waits on its open children: the daemon runs no phase of its own work, and holds the " +
			"start it had, while a child of it is open."
	}},
	record.HeldDesignGate: {states: []api.WhyState{api.WhyBlocked, api.WhyUnlisted}, sentence: func(heldBy string) string {
		return "The design gate of its tree stands shut: " + heldBy + " waits for a person's approval of each gated " +
			"step's document at its current version, and the daemon starts no issue of that tree until it opens."
	}},
	record.HeldChildrenBeforeRetro: {states: []api.WhyState{api.WhyUnlisted}, sentence: func(heldBy string) string {
		return "It passed the last step of its task, which is not the owner's acceptance, so the daemon holds it before its retro " +
			"while these issues beneath it are still in the workflow: " + heldBy + ". Its retro does not start while one of them is."
	}},
	record.HeldTaskStopped: {states: []api.WhyState{api.WhyUnlisted}, sentence: func(string) string {
		return "Its task was stopped, by its owner or by a failed step that had no step to return to, so no step of the task runs " +
			"until a later version of its plan changes the task (register_plan) or, on a root, a person sets it todo; a retry of its hold starts none."
	}},
	record.HeldAtWork: {states: []api.WhyState{api.WhyUnlisted}, sentence: func(string) string {
		return "It stands in a phase that keeps no admission slot, and the waiting line does not carry it: " +
			"its workers run as they did, and no other issue holds it."
	}},
	record.HeldUnclassified: {states: []api.WhyState{api.WhyUnlisted}, sentence: func(string) string {
		return "The daemon holds it in the workflow, and it stands in neither the issues at work nor the waiting line, " +
			"so no slot has been offered to it. No rule of the held list says what it waits for."
	}},
}

type heldSentence struct {
	states   []api.WhyState
	sentence func(heldBy string) string
}

func heldWordReason(state api.WhyState, cause record.HeldIssue) (string, bool) {
	entry, listed := heldSentences[cause.Reason]
	serves := listed && slices.Contains(entry.states, state)
	if !serves {
		entry = heldSentences[record.HeldUnclassified]
	}
	return entry.sentence(englishIssues(cause.HeldBy)), serves
}

func heldReason(state api.WhyState, cause record.HeldIssue, gates map[string]record.TreeGate) (string, bool) {
	reason, serves := heldWordReason(state, cause)
	if serves && cause.Reason == record.HeldDesignGate && len(cause.HeldBy) == 1 {
		if words := basisGateReason(cause.HeldBy[0], gates[cause.HeldBy[0]]); words != "" {
			return words, true
		}
	}
	return reason, serves
}

func basisGateReason(root string, gate record.TreeGate) string {
	steps := gate.Required()
	if !slices.ContainsFunc(steps, func(step record.DesignStep) bool { return gate.Rows[step].Basis != nil }) {
		return ""
	}
	words := []string{"The design gate of its tree stands shut, and the daemon starts no issue of that tree until it opens."}
	for _, step := range steps {
		row, registered := gate.Rows[step]
		switch {
		case !registered:
			words = append(words, fmt.Sprintf("No document of %s is registered for its %s step.", root, step))
		case row.OnBasis():
			words = append(words, fmt.Sprintf("The %s step of %s stands open on an ancestor's approval: a person's approval of the %s of %s stands for its version %d.",
				step, root, step.Document(), row.Basis.Issue, row.Basis.Version))
		case row.PendingOnBasis():
			words = append(words, fmt.Sprintf("The %s step of %s waits on the ancestor's approval request %s, which asks a person to approve version %d of the %s of %s.",
				step, root, row.Basis.Pending.Ask, row.Basis.Version, step.Document(), row.Basis.Issue))
		case record.GateOpen(row):
			words = append(words, fmt.Sprintf("The %s step of %s stands open on a person's approval.", step, root))
		default:
			words = append(words, fmt.Sprintf("The %s step of %s waits for a person's approval of its %s at version %d.",
				step, root, step.Document(), row.LatestVersion))
		}
	}
	return strings.Join(words, " ")
}

func englishIssues(keys []string) string {
	if len(keys) < 2 {
		return strings.Join(keys, "")
	}
	return strings.Join(keys[:len(keys)-1], ", ") + " and " + keys[len(keys)-1]
}
