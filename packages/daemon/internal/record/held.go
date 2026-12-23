package record

import (
	"slices"
	"sort"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// HeldReason is the one word for why the daemon runs nothing of an issue its own record holds in
// the workflow and queues it nowhere: an issue that stands in neither the active set nor the
// waiting line stands in the held list with this word beside it (C1 of dispatch://INFRA-3107).
// The words are a closed list, read in one order by one ladder (HeldReasonOf), so that the
// projected state and the controller's tick give one issue one word rather than each naming
// whichever hold it noticed first.
type HeldReason string

// The words of C1. The order they are read in is the order of the ladder's own body and
// is written there alone; this block is the vocabulary, one constant per word.
const (
	// HeldRootMergeRead is an issue of a tree whose root's request for new work waits for the
	// daemon's read of its earlier merge (Issue.MergeReadWaits, with the root's status todo, which
	// the read's apply keys on): the root stands at done, under the linger its close armed, and no
	// queued root (QueuedRoot), so nothing of its tree opens and none of its members a
	// re-admission owed their return is started before the read places the root, or, where the
	// read ended unread or stopped, before a person ends the wait: a link of the merged pull
	// request on the root, or its backlog and then todo (the merge-unread notice names both). It
	// stands first, above tree_closed and design_gate, which are also true of such an issue (the
	// first while the root's linger still runs, the second once it has run out, since the
	// re-admission cleared the gate) and name neither the read nor the person's act.
	HeldRootMergeRead HeldReason = "root_merge_read"
	// HeldTreeClosed is an issue of a tree whose root has finished or lingers after its close, or a
	// member of a tree whose re-admitted root waits in the line, its design gate open, for the
	// promotion that opens its tree again (reopensAtPromotion): the daemon starts no issue of such a
	// tree, and in that last case the root's promotion is what ends the hold.
	HeldTreeClosed HeldReason = "tree_closed"
	// HeldTreeParked is an issue of a tree that was parked, its root in backlog or icebox: the
	// two statuses of OutOfWorkflowStatuses that stop work without finishing it.
	HeldTreeParked HeldReason = "tree_parked"
	// HeldLabelOff is a root of its own tree whose record says the Legion label is off
	// (Issue.HandedOver): nothing hands it to the daemon.
	HeldLabelOff HeldReason = "label_off"
	// HeldAncestry is a root whose Dispatch chain names a live root that is not itself: it
	// stands as that tree's unreleased work (the ancestry hold of Waiting).
	HeldAncestry HeldReason = "ancestry"
	// HeldRootAwaitingPerson is an issue of a tree whose root has handed work to a person
	// (Issue.AwaitingPerson, answered or not): the daemon starts no issue of that tree before
	// that root resumes.
	HeldRootAwaitingPerson HeldReason = "root_awaiting_person"
	// HeldAwaitingChildren is a parent that holds a phase start because a Dispatch child of it is
	// still open (Issue.Phase awaiting_children): the daemon runs no phase of the parent's own
	// work and holds the start it had while a child of it is open.
	HeldAwaitingChildren HeldReason = "awaiting_children"
	// HeldDesignGate is an issue of a tree whose design gate stands shut at a step that holds the
	// tree (TreeGate.Open over TreeSteps): a step the deployment gates, or a criteria step the root
	// registered beside a deployment that gates spec and not criteria.
	HeldDesignGate HeldReason = "design_gate"
	// HeldDispatchBlocker is an issue an unfinished Dispatch issue holds where it stands
	// (blockers.Holds, which fills LineFacts.Held).
	HeldDispatchBlocker HeldReason = "dispatch_blocker"
	// HeldChildrenFirst is a parent whose own Dispatch children are still open: none of its own
	// work starts while they stand open (LineFacts.ChildWaits).
	HeldChildrenFirst HeldReason = "children_first"
	// HeldChildrenBeforeRetro is a parent whose task's last step is not the owner's acceptance,
	// held before its retro while a hold on its acceptance holds it (HoldForChildren,
	// HeldForChildren): issues beneath it whose work has still to happen (WorkBeneath), roots that
	// rest on its approval still in the workflow, or open Dispatch children of it. heldBy names
	// each issue of the first of them that holds it, in R8's order (retroHeldBy), as the retro-held
	// notice and the refusal of a retry name them. Once none of them holds it in a tree that runs,
	// the hold ends and the daemon starts the retro itself (workflow's StartHeldRetro). It stands
	// below every word that speaks of the issue's tree, a Dispatch link or an ancestor, because each
	// of those holds the issue whatever its own hold is, and above at_work and unclassified, which
	// it read before it had a word of its own: at_work's sentence, that the issue's workers run, is
	// false of an issue its hold stopped, and unclassified says that no rule names what the issue
	// waits for, where this word names it.
	HeldChildrenBeforeRetro HeldReason = "children_before_retro"
	// HeldTaskStopped is an issue whose task was stopped, by its owner or by a failed step with no
	// step to return to (HoldTaskStopped), and that keeps no slot where it stands: for example,
	// one held from accepting, retro or merging with no live binding (SlotRule.KeepsSlotAt).
	// No issue holds it, so heldBy is empty. A later plan version from its owner that changes the
	// stopped task, or a person's todo on the root, ends the hold (workflow's startAtFirstStep and
	// waitForFirstStep). A task stopped at a step keeps that step's slot and stands in the active
	// set. A task that keeps its slot but holds none reads unclassified. The two hold reasons,
	// task_stopped and children_before_retro, cannot apply to the same issue.
	HeldTaskStopped HeldReason = "task_stopped"
	// HeldCloseWaits is an issue whose pull request merged and whose close waits
	// (record.Issue.CloseWait): for a check of its goal, its production check, a reported defect, an
	// open next change, or an issue beneath it, which is why it stands in phase.Verifying. No role
	// works that phase (no place of a task's line runs as it) and it keeps no slot
	// (PhaseKeepsSlot), and the record holds it in the workflow, so a parent's close and a root's
	// close wait for it. No issue holds it, so heldBy is empty. The close itself ends the hold
	// (workflow's judgeClose). It stands below every word that speaks of the issue's tree, a
	// Dispatch link or an ancestor, each of which holds the issue whatever its own phase, and above
	// at_work and unclassified, which it read before it had
	// a word of its own: at_work's sentence, that the issue's workers run, is false of a merged
	// issue no role works. `why` serves its close's sentence (projection's closeWaitReason), which
	// names the first thing the close waits for.
	HeldCloseWaits HeldReason = "close_waits"
	// HeldAtWork is the ladder's `!KeepsSlot(issue)` for an issue not standing in held: an issue
	// that keeps none of the cap's slots where it stands, whose workers run as they did and which
	// no other issue holds. KeepsSlot is asked of the rule the ladder's facts carry
	// (LineFacts.KeepsSlot): under the daemon's own rule it requires InWorkflow and
	// SlotRule.KeepsSlotAt at the phase StandsAt reads. HeldList keeps only InWorkflow candidates,
	// so the issues that read this word are in accepting, retro or merging with no live binding.
	// Their sign-off, retro and merge run on no slot. An issue held from one of those phases can
	// also keep no slot, but its hold stops its work, so it does not read this word: a parent held
	// for its children reads children_before_retro, a stopped task reads task_stopped, and any
	// other hold falls to unclassified (HeldReasonOf states why at the clause). Of the issues
	// that read at_work, one whose tree runs is served no `why` (projection's atWorkInSlotlessPhase),
	// so `why` serves this word's sentence only to a member in accepting, retro or merging with
	// no live binding whose tree runs nothing.
	// This is the one statement of that; every other reader points here.
	HeldAtWork HeldReason = "at_work"
	// HeldUnclassified is an issue none of the words above is true of (C2). The record holds
	// it in the workflow and no rule here says what it waits for, which is a gap in the words
	// and not in the list: the issue has a place, and a reader can see that it needs one.
	HeldUnclassified HeldReason = "unclassified"
)

// HeldReasons is every word in the order HeldReasonOf reads them, named once for a reader
// that must print or walk them in that order rather than keep an order of its own. Two read it:
// the operator's `admission.held` line (`legion state`), which counts each word and prints the
// counts in this order, so two readings of one state print one line; and HeldBefore, which the
// test of `why`'s sentence table (the projection's heldSentences) holds that table to. The table
// states which words `why` serves under which state. The order is decided in HeldReasonOf's own
// body, and this list must follow that body's cases exactly, since a reorder here moves the
// words that test requires of the table; a word added there is added here and to
// `LEGION_HELD_REASONS` in `packages/contracts/src/legion-api.ts`.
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

// HeldBefore reports whether the ladder reads word before other (HeldReasons, HeldReasonOf). It
// is false where either is not a word of HeldReasons, so the zero row's empty word stands
// before nothing. The test of `why`'s sentence table (the projection's heldSentences) requires
// the table to serve under `blocked` exactly the words HeldBefore reads before dispatch_blocker;
// the table states the rule that serves them.
func HeldBefore(word, other HeldReason) bool {
	rank, otherRank := slices.Index(HeldReasons, word), slices.Index(HeldReasons, other)
	return rank >= 0 && rank < otherRank
}

// HeldIssue is one issue the daemon's record holds in the workflow that stands in neither the
// active set nor the waiting line: its key, the one word for why (HeldReason) and the issues that
// hold it. It is declared here, below every reader, as BlockedIssue is declared in
// outbox_notices.go, so the state's admission.held and the controller's tick notice carry one shape
// rather than two that could drift.
//
// heldBy is absent where no issue holds the one that waits — a root whose label is off, an issue
// whose task was stopped, or an issue none of the other words is true of — so the field carries
// omitempty and this row gets no MarshalJSON writing an empty array for it. That is the one way
// the row differs from BlockedIssue, whose MarshalJSON writes [] for blockedBy because every row
// of that list names at least one blocker and a reader of it would have to answer for a null.
type HeldIssue struct {
	Issue  string     `json:"issue"`
	Reason HeldReason `json:"reason"`
	HeldBy []string   `json:"heldBy,omitempty"`
}

// HeldFacts is everything the ladder reads beside the issue itself, built once by whoever
// classifies: the pass that builds the line builds it at the top (Waiting) and the assembly
// builds the same thing from the same calls (HeldList), so a drop site and the backstop that
// answers for a candidate no drop site saw read one set of facts and give one answer.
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

// RetroHolds is what a pass's facts show of the three holds on the acceptance of a parent held
// before its retro (HoldForChildren), each by key: the issues beneath it whose work has still to
// happen (Beneath, openBeneathIn), the roots still in the workflow that rest on its approval (Resting,
// RestingRootsOn), and its open Dispatch children (Open, readChildWaits), the same three the
// workflow reads to hold the parent and to release it (workflow's acceptanceHeld). ReadLineFacts
// puts them together once for each such parent (LineFacts.RetroHolds, retroHoldsOf).
type RetroHolds struct {
	Beneath, Resting, Open []string
}

// None says none of the three holds the parent.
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

// HeldReasonOf is the ladder of C1: the words read in one order, the first that is true of
// the issue being its word, with the issues that clause names beside it and nothing where the
// clause names none. The order is the whole of the rule — a member of a closed tree is
// tree_closed and not design_gate, though its gate is shut too — and this body is the one
// statement of it, so that the drop sites of the waiting line (Waiting) and the backstop that
// answers for a candidate none of them saw (HeldList) cannot give one issue two words. A reader
// that must walk the words in this order, or ask whether one word is read before another, reads
// HeldReasons or HeldBefore, which is this body's order written out (HeldReasons says who reads
// it and why the list must follow this body).
//
// The state and the controller's tick both read it, over the same candidates and the same facts,
// so one issue reads one word wherever it is read.
//
// Status is the daemon's own status field throughout, never DispatchStatus: it is what
// OutOfWorkflow reads, and what the linger's hand-over of a closed tree's members reads, so a
// word that says a tree is closed and a release that acts on it agree. The linger tree_closed
// reads is the one still running at the moment the pass read the record (Lingering,
// LineFacts.Now), never Issue.Lingers, which stays true for ever once a deadline was armed: every
// park arms one (workflow's beginLinger) and nothing but a re-admission or a request on the root
// clears it (admit's readmit and continueChange), so the broader reading would give every parked
// tree's member tree_closed and leave tree_parked unreachable.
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

// HeldList is the held list of one pass: every candidate that stands in neither the active set
// nor the waiting line, with the word for why. It is the one assembly, and the state and the
// tick both call it, so the two lists are built alike from the two readers' own records.
//
// issues is the same list the caller gave Waiting, and the candidates are the records of it the
// daemon holds in the workflow (InWorkflow, its own name for that): the facts are built over
// the whole list, so a closed or parked root among the records is found, and only a candidate
// takes a row. Both callers ask the same of their candidates, so the filter is read here and
// neither has to remember it. dropped is what the pass left behind (Waiting's second answer),
// and line is the line it built.
//
// A key a slot row names and a key the line names take no row: the active set and the waiting
// line already hold them, and a deferral the other loop went on to place is dropped here. The
// first row dropped holds for a key is the one kept, so an issue two loops passed over keeps the
// word of the first site that left it behind. A candidate dropped names nowhere reads the ladder
// here (HeldReasonOf) over the same facts the drop sites read.
//
// The rows are sorted by issue key, which gives the state's body and the tick's notice a stable
// order.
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
