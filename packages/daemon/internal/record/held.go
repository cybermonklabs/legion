package record

import (
	"slices"
	"sort"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

type HeldReason string

const (
	HeldRootMergeRead       HeldReason = "root_merge_read"
	HeldTreeClosed          HeldReason = "tree_closed"
	HeldTreeParked          HeldReason = "tree_parked"
	HeldLabelOff            HeldReason = "label_off"
	HeldAncestry            HeldReason = "ancestry"
	HeldRootAwaitingPerson  HeldReason = "root_awaiting_person"
	HeldAwaitingChildren    HeldReason = "awaiting_children"
	HeldDesignGate          HeldReason = "design_gate"
	HeldDispatchBlocker     HeldReason = "dispatch_blocker"
	HeldChildrenFirst       HeldReason = "children_first"
	HeldChildrenBeforeRetro HeldReason = "children_before_retro"
	HeldTaskStopped         HeldReason = "task_stopped"
	HeldCloseWaits          HeldReason = "close_waits"
	HeldAtWork              HeldReason = "at_work"
	HeldUnclassified        HeldReason = "unclassified"
)

var HeldReasons = []HeldReason{
	HeldRootMergeRead,
	HeldTreeClosed,
	HeldTreeParked,
	HeldLabelOff,
	HeldAncestry,
	HeldRootAwaitingPerson,
	HeldAwaitingChildren,
	HeldDesignGate,
	HeldDispatchBlocker,
	HeldChildrenFirst,
	HeldChildrenBeforeRetro,
	HeldTaskStopped,
	HeldCloseWaits,
	HeldAtWork,
	HeldUnclassified,
}

func HeldBefore(word, other HeldReason) bool {
	rank, otherRank := slices.Index(HeldReasons, word), slices.Index(HeldReasons, other)
	return rank >= 0 && rank < otherRank
}

type HeldIssue struct {
	Issue  string     `json:"issue"`
	Reason HeldReason `json:"reason"`
	HeldBy []string   `json:"heldBy,omitempty"`
}

type HeldFacts struct {
	ByKey map[string]Issue
	Live  map[string]struct{}
	Facts LineFacts
}

func (f HeldFacts) treeRoot(tree string) (Issue, bool) {
	if root, recorded := f.ByKey[tree]; recorded {
		return root, true
	}
	root, recorded := f.Facts.Roots[tree]
	return root, recorded
}

func liveAncestry(issue Issue, live map[string]struct{}) []string {
	var under []string
	for _, key := range issue.Ancestry {
		if _, above := live[key]; above && key != issue.Key {
			under = append(under, key)
		}
	}
	return under
}

func reopensAtPromotion(root Issue, facts LineFacts) bool {
	gate := facts.Gates[root.Key]
	return gate.Open() && QueuedRoot(root, facts.Lifecycles[root.Key], gate)
}

func openChildren(wait ChildWait) []string {
	children := make([]string, len(wait.Open))
	for i, child := range wait.Open {
		children[i] = child.Key
	}
	return children
}

func openBeneathIn(issue Issue, chain map[string]Issue) []string {
	members := make([]Issue, 0, len(chain))
	for _, member := range chain {
		if member.Tree == issue.Tree {
			members = append(members, member)
		}
	}
	if open := WorkBeneath(issue, members); len(open) > 0 {
		return open
	}
	return nil
}

type RetroHolds struct {
	Beneath, Resting, Open []string
}

func (h RetroHolds) None() bool {
	return len(h.Beneath) == 0 && len(h.Resting) == 0 && len(h.Open) == 0
}

func retroHoldsOf(pass *passChain, held []string, children map[string]ChildWait, resting map[string][]RestingRoot) map[string]RetroHolds {
	if len(held) == 0 {
		return nil
	}
	own, chain := pass.own(), pass.chain()
	holds := make(map[string]RetroHolds, len(held))
	for _, key := range held {
		roots := make([]string, len(resting[key]))
		for i, root := range resting[key] {
			roots[i] = root.Key
		}
		holds[key] = RetroHolds{Beneath: openBeneathIn(own[key], chain), Resting: roots, Open: openChildren(children[key])}
	}
	return holds
}

func retroHeldBy(issue Issue, facts LineFacts) []string {
	switch holds := facts.RetroHolds[issue.Key]; {
	case len(holds.Beneath) > 0:
		return holds.Beneath
	case len(holds.Resting) > 0:
		return holds.Resting
	case len(holds.Open) > 0:
		return holds.Open
	}
	return nil
}

func HeldReasonOf(issue Issue, facts HeldFacts) (HeldReason, []string) {
	root, recorded := facts.treeRoot(issue.Tree)
	switch {
	case recorded && root.MergeReadWaits && root.Status == "todo":
		return HeldRootMergeRead, []string{issue.Tree}
	case recorded && (root.Status == DoneStatus || Lingering(root, facts.Facts.Now) ||
		(!claim.IsTreeRoot(issue.Key, issue.Tree) && reopensAtPromotion(root, facts.Facts))):
		return HeldTreeClosed, []string{issue.Tree}
	case recorded && ParkedPastLinger(root, facts.Facts.Now):
		return HeldTreeParked, []string{issue.Tree}
	case claim.IsTreeRoot(issue.Key, issue.Tree) && !issue.HandedOver:
		return HeldLabelOff, nil
	}
	if ancestry := liveAncestry(issue, facts.Live); len(ancestry) > 0 {
		return HeldAncestry, ancestry
	}
	switch {
	case recorded && root.AwaitingPerson():
		return HeldRootAwaitingPerson, []string{issue.Tree}
	case issue.Phase == phase.AwaitingChildren:
		return HeldAwaitingChildren, openChildren(facts.Facts.StartedParentWaits[issue.Key])
	case recorded && !facts.Facts.Gates[issue.Tree].Open():
		return HeldDesignGate, []string{issue.Tree}
	}
	if blockedBy := facts.Facts.Held[issue.Key]; len(blockedBy) > 0 {
		return HeldDispatchBlocker, blockedBy
	}
	if children := facts.Facts.ChildWaits[issue.Key]; len(children.Open) > 0 {
		return HeldChildrenFirst, openChildren(children)
	}
	switch {
	case HeldForChildren(issue):
		return HeldChildrenBeforeRetro, retroHeldBy(issue, facts.Facts)
	case HeldFor(issue, HoldTaskStopped) && !facts.Facts.KeepsSlot(issue):
		return HeldTaskStopped, nil
	}
	if issue.Phase == phase.Verifying {
		return HeldCloseWaits, nil
	}
	if !facts.Facts.KeepsSlot(issue) && issue.Phase != phase.Held {
		return HeldAtWork, nil
	}
	return HeldUnclassified, nil
}

func HeldList(issues []Issue, slots []Slot, line []LineEntry, dropped []HeldIssue, facts LineFacts) []HeldIssue {
	held := HeldFacts{
		ByKey: passOver(issues, facts).own(),
		Live:  LiveRoots(issues, facts),
		Facts: facts,
	}
	placed := make(map[string]struct{}, len(slots)+len(line))
	for _, slot := range slots {
		placed[slot.Issue] = struct{}{}
	}
	for _, entry := range line {
		placed[entry.Issue.Key] = struct{}{}
	}
	reported := make(map[string]HeldIssue, len(dropped))
	for _, row := range dropped {
		if _, seen := reported[row.Issue]; !seen {
			reported[row.Issue] = row
		}
	}
	rows := make([]HeldIssue, 0, len(issues))
	for _, issue := range issues {
		if !InWorkflow(issue) {
			continue
		}
		if _, stands := placed[issue.Key]; stands {
			continue
		}
		row, named := reported[issue.Key]
		if !named {
			reason, heldBy := HeldReasonOf(issue, held)
			row = HeldIssue{Issue: issue.Key, Reason: reason, HeldBy: heldBy}
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Issue < rows[j].Issue })
	return rows
}
