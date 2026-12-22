package admit

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// adoption is a recorded issue that joins the live tree of target, that tree's root, recorded
// under the Dispatch parent and held on the blockers of child, the release's own read of it: a
// queued root with every record of its own tree (workflow's Engine.Adopt), or, where member
// holds, a member of a closed or a parked tree the release named (Engine.AdoptMember). The flag
// is read off the record once, where the wave sorts the children it was given, so the loop that
// writes asks no question again.
type adoption struct {
	issue, target record.Issue
	child         intake.AdoptedChild
	member        bool
}

// adoptChildren applies an architect's release of children recorded outside its tree: each root
// that queued in admission before a person made it a child of fact.Tree joins that tree with every
// record of its own (workflow's Engine.Adopt), under the Dispatch parent the release read, and the
// release owes the pass that promotes the line by the pass rule (Apply), as any other fact that
// wrote records does, so a released child takes its slot and starts its first phase in the owed
// pass. It reports no slot, since it releases none itself.
// A child already recorded in fact.Tree needs nothing, and a member of another child's queued tree
// joins with that child.
//
// A released child that is a member of another tree joins by workflow's Engine.AdoptMember: a
// member of a closed tree alone, which is C4 of dispatch://INFRA-3107 (the daemon starts no issue
// of the tree it stood in, and the tree that takes it takes the one issue the architect released,
// never the rest of that tree), and a member of a parked tree with every record of that tree
// beneath it (Engine.Moving). A record of those that holds an admission slot is work the daemon
// has already started, which the release leaves where it stands: the slot rows are read once for
// the wave, beside the root of fact.Tree, and such a record refuses the wave by name, naming the
// released child (intake.ChildNotAdoptable). A member the wave names beside an ancestor of it
// whose release moves it joins with that ancestor, keeping the parent its record carries.
//
// The wave is one decision: when any child cannot join (workflow's AdoptionRefusal), or the tree
// is not live when the first child that could join is asked about, that refusal is the answer and
// nothing is written, no adoption and no promotion, since intake commits a refused fact.
// Reconcile's holds do not apply: the release's own Dispatch read just proved each child's parent
// chain reaches the tree.
func (a *operation) adoptChildren(ctx context.Context, tx pgx.Tx, fact intake.ChildAdoption) ([]string, *intake.Refusal, error) {
	var outside []adoption
	seen := make(map[string]bool, len(fact.Children))
	for _, child := range fact.Children {
		if seen[child.Issue] {
			continue
		}
		seen[child.Issue] = true
		stored, err := a.store.Issue(ctx, tx, child.Issue)
		if err != nil {
			return nil, nil, fmt.Errorf("read released child %s: %w", child.Issue, err)
		}
		if stored != nil && stored.Tree != fact.Tree {
			outside = append(outside, adoption{issue: *stored, child: child,
				member: !claim.IsTreeRoot(stored.Key, stored.Tree)})
		}
	}
	// The tree's root, its liveness and the project's slot rows are read once for every child the
	// release asks about.
	var root *record.Issue
	live := false
	var slotted map[string]record.Slot
	if len(outside) > 0 {
		var err error
		if root, err = a.store.Issue(ctx, tx, fact.Tree); err != nil {
			return nil, nil, fmt.Errorf("read the root of %s: %w", fact.Tree, err)
		}
		if root != nil {
			if live, err = record.TreeLive(ctx, a.store, tx, *root, a.engine.GatedSteps()); err != nil {
				return nil, nil, fmt.Errorf("read whether the tree of %s is live: %w", fact.Tree, err)
			}
		}
		rows, err := a.store.Slots(ctx, tx)
		if err != nil {
			return nil, nil, fmt.Errorf("read the admission slots for the release of %s: %w", fact.Tree, err)
		}
		slotted = make(map[string]record.Slot, len(rows))
		for _, slot := range rows {
			slotted[slot.Issue] = slot
		}
	}
	queued := make(map[string]bool, len(outside))
	for _, child := range outside {
		if !child.member {
			queued[child.issue.Key] = true
		}
	}
	// carried is each record a member's release moves beneath that member (Engine.Moving).
	carried := make(map[string]bool)
	var joining []adoption
	for _, child := range outside {
		if child.member && queued[child.issue.Tree] {
			continue
		}
		refusal, err := a.engine.AdoptionRefusal(ctx, tx, child.issue, fact.Tree)
		if err != nil {
			return nil, nil, fmt.Errorf("read whether %s joins the tree of %s: %w", child.issue.Key, fact.Tree, err)
		}
		if refusal != nil {
			return nil, refusal, nil
		}
		if !live {
			return nil, intake.ChildNotAdoptable(child.issue.Key, fact.Tree, fmt.Sprintf("the tree of %s is not live", fact.Tree)), nil
		}
		if child.member {
			moving, _, err := a.engine.Moving(ctx, tx, child.issue)
			if err != nil {
				return nil, nil, fmt.Errorf("read what the release of %s moves into the tree of %s: %w", child.issue.Key, fact.Tree, err)
			}
			// A record that holds an admission slot is at work in the tree it stands in, and the
			// daemon keeps what it started out of the route.
			for _, moved := range moving {
				slot, holds := slotted[moved.Key]
				if !holds {
					continue
				}
				why := fmt.Sprintf("it holds admission slot %d in the tree of %s", slot.Index, child.issue.Tree)
				if moved.Key != child.issue.Key {
					why = fmt.Sprintf("%s, beneath it, holds admission slot %d in the tree of %s", moved.Key, slot.Index, child.issue.Tree)
				}
				return nil, intake.ChildNotAdoptable(child.issue.Key, fact.Tree, why), nil
			}
			for _, moved := range moving[1:] {
				carried[moved.Key] = true
			}
		}
		// A live tree's root is recorded.
		child.target = *root
		joining = append(joining, child)
	}
	for _, child := range joining {
		if carried[child.issue.Key] {
			continue
		}
		join := a.engine.Adopt
		if child.member {
			join = a.engine.AdoptMember
		}
		if err := join(ctx, tx, child.issue, child.target, child.child); err != nil {
			return nil, nil, fmt.Errorf("adopt %s into the tree of %s: %w", child.issue.Key, fact.Tree, err)
		}
	}
	a.oweWritten(ctx)
	return nil, nil, nil
}

// adoptQueuedRoots moves every todo root of this project, waiting in admission's queue or not yet
// handed to Legion, into the live tree its recorded parent runs in, when that root never ran as a
// tree of its own (workflow's AdoptionRefusal, Engine.Adopt): a person made it a child of that tree,
// so it takes no slot and no architect as a root of its own, and runs in the tree as any of its
// todo children does: a slot and its own architect come with its first phase start (workflow's
// Engine.StartFirstPhase). A candidate is a recorded root of this project in todo whose parent is
// recorded in a tree other than its own. One that ran as a tree of its own, or carries a run
// handed over to it, keeps queueing as its own root: taking it out of the line would strand its
// run with nobody told. So does one handed over as a root of its own (record.Issue.HandedOverFrom),
// its old root's re-admission included: the hand-over made it a tree of its own for good. A key
// Reconcile holds, the candidate's or its target's, is left for release to apply first, when
// respectHolds is set.
//
// Only a root is a candidate here, so no member of a closed or a parked tree is moved by a pass:
// an architect's release alone adopts such a member (adoptChildren, workflow's
// Engine.AdoptMember), and until one releases it the member stands in admission.held with the
// reason tree_closed or tree_parked.
//
// It loops until a pass adopts nothing, and returns the read that pass took (readPass, with the
// transaction's count of the rows a judgement reads): it wrote nothing, so the issues, slots and
// line facts are the record as it stands, and promotion reuses them rather than reading the tree
// lifecycles, the gates and the owed starts a second time. Each adoption makes a root a member,
// never a root again, so the roots bound the passes. A candidate whose target root is itself a
// candidate waits for the next pass, so nested queued roots join the live tree at the top once
// each, rather than passing through the queued tree between; candidates whose parents form a
// cycle are each other's targets and stay roots of their own.
//
// It reads the project's live records (record.Store.LiveIssues), or takes the pass's last read
// where it still stands (standingRead): the rank read's check of its answer judged the records
// in this transaction just before its pass (applyRankRead), so that pass reads them no second
// time. Each pass after an adoption reads them again (readPass) without asking whether that read
// stands: the adoption wrote the issues row of each member it moved (workflow's moveIntoTree), a
// table a judgement reads, so it stands no longer (lastStands). A candidate's parent may be a
// finished child of a live tree, which that read leaves out, so the parents it does not hold are
// read by key (record.Store.IssuesOf); a target is a live tree's root, which it always holds.
func (a *operation) adoptQueuedRoots(ctx context.Context, tx pgx.Tx, respectHolds bool) (passRead, error) {
	take := a.standingRead
	for {
		read, err := take(ctx, tx)
		if err != nil {
			return passRead{}, err
		}
		issues, facts := read.issues, read.facts
		// A target whose tree is not live is skipped here, so every target asked about is live.
		live := record.LiveRoots(issues, facts)
		recorded := make(map[string]record.Issue, len(issues))
		for _, issue := range issues {
			recorded[issue.Key] = issue
		}
		var queued []record.Issue
		var unread []string
		for _, issue := range issues {
			if !claim.IsTreeRoot(issue.Key, issue.Tree) || issue.Status != "todo" || issue.Parent == nil {
				continue
			}
			queued = append(queued, issue)
			if _, ok := recorded[*issue.Parent]; !ok && !slices.Contains(unread, *issue.Parent) {
				unread = append(unread, *issue.Parent)
			}
		}
		parents, err := a.store.IssuesOf(ctx, tx, a.project, unread)
		if err != nil {
			return passRead{}, fmt.Errorf("read the parents of the queued roots: %w", err)
		}
		for _, parent := range parents {
			recorded[parent.Key] = parent
		}
		var candidates []adoption
		for _, issue := range queued {
			parent, ok := recorded[*issue.Parent]
			if !ok {
				continue
			}
			target, ok := recorded[parent.Tree]
			if !ok || target.Key == issue.Key || respectHolds && (a.held(issue.Key) || a.held(target.Key)) {
				continue
			}
			if _, ok := live[target.Key]; !ok {
				continue
			}
			refusal, err := a.engine.AdoptionRefusal(ctx, tx, issue, target.Key)
			if err != nil {
				return passRead{}, fmt.Errorf("read whether %s joins the tree of %s: %w", issue.Key, target.Key, err)
			}
			if refusal == nil {
				// The sweep reads no Dispatch, so a candidate it adopts carries only its
				// recorded parent: what it waits on is the mirror's, which enterChild reads.
				candidates = append(candidates, adoption{issue: issue, target: target, child: intake.AdoptedChild{Issue: issue.Key, Parent: *issue.Parent}})
			}
		}
		adopted := false
		for _, candidate := range candidates {
			if slices.ContainsFunc(candidates, func(other adoption) bool { return other.issue.Key == candidate.target.Key }) {
				continue
			}
			if err := a.engine.Adopt(ctx, tx, candidate.issue, candidate.target, candidate.child); err != nil {
				return passRead{}, fmt.Errorf("adopt %s into the tree of %s: %w", candidate.issue.Key, candidate.target.Key, err)
			}
			adopted = true
		}
		if !adopted {
			return read, nil
		}
		take = a.readPass
	}
}

// handOverClosedTreesReturns hands over, as a tree of its own, each member of issues whose backlog
// stop a person's move out of backlog ended (record.Issue.ReturnsFromBacklog) while its tree is
// closed: its root is done with no linger left to run (record.Lingering, at admission's clock), the
// rule of the engine's closedTreesMember. The linger's end left that member in its tree because
// Dispatch stopped it then, and the closed tree offers it no slot (record.Waiting), so without this
// the person's move would start nothing. The move asks for the work, which runs as ordinary
// admission runs a root that never ran (R14 of dispatch://INFRA-3570/spec): the engine ends the
// member's backlog episode and queues the linger end's own fenced hand-over
// (workflow's HandOverFromClosedTree), and the closed root stays closed. The root is read from the
// pass's own records, or from the done roots they leave out (record.LineFacts.Roots), so the pass
// reads nothing per issue. A key held is left for its own release. It says whether it handed any.
func (a *operation) handOverClosedTreesReturns(ctx context.Context, tx pgx.Tx, issues []record.Issue, facts record.LineFacts, held func(string) bool) (bool, error) {
	roots := make(map[string]record.Issue)
	for _, issue := range issues {
		if claim.IsTreeRoot(issue.Key, issue.Tree) {
			roots[issue.Key] = issue
		}
	}
	now := a.now()
	handed := false
	for _, member := range issues {
		if claim.IsTreeRoot(member.Key, member.Tree) || !member.ReturnsFromBacklog() || held(member.Key) {
			continue
		}
		root, ok := roots[member.Tree]
		if !ok {
			root, ok = facts.Roots[member.Tree]
		}
		if !ok || root.Status != record.DoneStatus || !root.Lingers() || record.Lingering(root, now) {
			continue
		}
		if err := a.engine.HandOverFromClosedTree(ctx, tx, root, member); err != nil {
			return handed, fmt.Errorf("hand %s over from the closed tree of %s: %w", member.Key, root.Key, err)
		}
		handed = true
	}
	return handed, nil
}
