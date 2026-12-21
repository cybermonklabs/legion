package record

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/childwait"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// ChildrenFirstCandidates is every issue of issues whose own first phase has not started yet and
// could: it stands at phase.Admitted, Dispatch still shows it in the workflow, its tree is not
// lingering, and its tree's design gate stands open. Those are the only issues whose first phase
// the children-first rule can hold, so they are the only parents whose Dispatch children that
// judgement reads (readChildWaits). The keys come out sorted, so one pass reads the same set in the
// same order whatever order the records arrived in.
//
// The open gate puts the start of the wait at the gate's opening, before the architect's
// design-approved turn releases the wave: before it a root's architect is still writing the spec,
// and its first phase is nothing the line would offer a slot to.
func ChildrenFirstCandidates(issues []Issue, gates map[string]TreeGate) []string {
	byKey := make(map[string]Issue, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
	}
	keys := make([]string, 0, len(issues))
	for _, issue := range issues {
		// The root must be among the records and must not linger. A root whose tree has left the
		// workflow is no part of a live read at all — its phase is done and its status is not
		// todo (Store.LiveIssues) — so an unrecorded root is a tree that has gone, and reading
		// the zero record's linger would answer false for exactly the case this test is for.
		root, recorded := byKey[issue.Tree]
		if issue.Phase != phase.Admitted || !InWorkflow(issue) || !recorded || root.Lingers() {
			continue
		}
		if !gates[issue.Tree].Open() {
			continue
		}
		keys = append(keys, issue.Key)
	}
	slices.Sort(keys)
	return keys
}

// StartedParents is every issue of issues whose phases have started and whose open Dispatch
// children are read (readChildWaits): it is in the workflow and stands at a start that open
// children can hold (childwait.StartPhase, StandsAt), owes its worker a start (owed,
// LineFacts.Owed), or already waits on its children (WaitsOnChildren). The keys come out sorted, as
// ChildrenFirstCandidates' do. It reads no design gate, and no children-first notice, held word or
// wait on another issue reads its children: those read LineFacts.ChildWaits alone.
func StartedParents(issues []Issue, owed map[string]OwedStart) []string {
	keys := make([]string, 0, len(issues))
	for _, issue := range issues {
		if !InWorkflow(issue) {
			continue
		}
		_, owes := owed[issue.Key]
		if at := StandsAt(issue); !childwait.StartPhase(string(at)) && at != phase.AwaitingChildren && !owes && !issue.WaitsOnChildren() {
			continue
		}
		keys = append(keys, issue.Key)
	}
	slices.Sort(keys)
	return keys
}

// readChildWaits makes the judgements of parents' open Dispatch children that one pass makes
// (ReadLineFacts) and writes them on facts: the children-first waits of the issues whose first
// phase has not started (ChildrenFirstCandidates, childWaits), kept only where the plan that first
// phase takes leaves the children inputs of its work (ownerFirstPlans, childwait.Inputs), in
// facts' childrenFirst; the open children of every started parent (StartedParents), in
// StartedParentWaits; and whether an owner gave the plan in force of each parent that waits on its
// children, in OwnerPlans. It returns the open children of each parent of held (RetroHeldParents).
// The children of started and held parents leave out the one child withoutHeldUnderAccepted leaves
// out. A parent with no open child has no entry. facts carry the gates each candidate is read
// against and the starts the project owes, and pass is the pass's one chain (passChain).
//
// Its reads do not grow with the number of parents: one of the mirror's children of every parent a
// judgement reads, one of the daemon's record of every child, one of the plan versions of the
// candidates and waiting parents, and a fixed number more for the candidates' first plans
// (ownerFirstPlans); none where no issue can wait on its children. It runs under the one fact lock
// every fact takes (intake.ApplyFact), so a read per parent would cost a round trip per parent on
// every fact.
func readChildWaits(ctx context.Context, tx pgx.Tx, store Store, project string, held []string, facts *LineFacts,
	pass *passChain,
) (map[string]ChildWait, error) {
	candidates := ChildrenFirstCandidates(pass.issues, facts.Gates)
	parents := StartedParents(pass.issues, facts.Owed)
	all := slices.Concat(candidates, parents, held)
	slices.Sort(all)
	children, err := store.DispatchChildren(ctx, tx, slices.Compact(all))
	if err != nil {
		return nil, err
	}
	waits, records, err := judgeChildren(ctx, tx, store, project, pass, children)
	if err != nil {
		return nil, err
	}
	own := pass.own()
	first := waitsOf(waits, candidates)
	firstKeys := slices.Sorted(maps.Keys(first))
	waiting := slices.DeleteFunc(slices.Clone(parents), func(key string) bool { return !own[key].WaitsOnChildren() })
	if planned := slices.Concat(firstKeys, waiting); len(planned) > 0 {
		versions, err := store.CurrentPlanVersions(ctx, tx, planned)
		if err != nil {
			return nil, err
		}
		for _, key := range waiting {
			if versions[key].Source == PlanSourceOwner {
				if facts.OwnerPlans == nil {
					facts.OwnerPlans = make(map[string]bool)
				}
				facts.OwnerPlans[key] = true
			}
		}
		owners, err := ownerFirstPlans(ctx, tx, store, own, firstKeys, versions)
		if err != nil {
			return nil, err
		}
		for _, key := range firstKeys {
			if !childwait.Inputs(owners[key]) {
				delete(first, key)
			}
		}
	}
	facts.childrenFirst = first
	facts.StartedParentWaits = withoutHeldUnderAccepted(waitsOf(waits, parents), records, pass)
	return withoutHeldUnderAccepted(waitsOf(waits, held), records, pass), nil
}

// ownerFirstPlans says, for each issue of keys, whether the first phase it waits to start takes a
// plan an owner gave, by the rules workflow's planFirstStep takes the plan by: none where the
// issue's plan group runs the project's default steps (Assignment.UsesDefaultPlan) or its current
// generation holds the default plan; its current generation's owner's plan where a giver of it owns
// the issue now (GivenByOwner); else, but on a next change (EarlierPlanForFirstStep), the newest
// plan in force that a present owner gave (PlansInForce). own holds the issues' records and versions
// their current generations' newest plan versions. Whatever the number of issues, it reads their
// plan groups, their plans in force and the trees of those whose givers are judged over their tree
// in one statement each, and nothing where keys is empty.
func ownerFirstPlans(ctx context.Context, tx pgx.Tx, store Store, own map[string]Issue, keys []string,
	versions map[string]PlanVersion,
) (map[string]bool, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	groups, err := store.AssignmentsFor(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	var judged []string
	for _, key := range keys {
		if !PlanGroupOf(groups[key]).UsesDefaultPlan() && versions[key].Source != PlanSourceDefault {
			judged = append(judged, key)
		}
	}
	if len(judged) == 0 {
		return nil, nil
	}
	inForce, err := store.PlansInForceOf(ctx, tx, judged)
	if err != nil {
		return nil, err
	}
	var trees []string
	for _, key := range judged {
		reads, err := givenOverTree(own[key], append([]PlanVersion{versions[key]}, inForce[key]...))
		if err != nil {
			return nil, err
		}
		if reads {
			trees = append(trees, own[key].Tree)
		}
	}
	slices.Sort(trees)
	members, err := store.TreeIssuesOf(ctx, tx, slices.Compact(trees))
	if err != nil {
		return nil, err
	}
	owners := make(map[string]bool, len(judged))
	for _, key := range judged {
		issue := own[key]
		ownersGave := func(version PlanVersion) (bool, error) {
			return givenByOwner(version, issue, func() ([]Issue, error) { return members[issue.Tree], nil })
		}
		if owners[key], err = firstPlanIsOwners(issue, versions[key], inForce[key], ownersGave); err != nil {
			return nil, err
		}
	}
	return owners, nil
}

// firstPlanIsOwners is ownerFirstPlans' answer for issue, whose current generation's newest plan
// version is current and whose plans in force are inForce, in the order they were given; ownersGave
// judges a version's givers (GivenByOwner).
func firstPlanIsOwners(issue Issue, current PlanVersion, inForce []PlanVersion, ownersGave func(PlanVersion) (bool, error)) (bool, error) {
	if current.Source == PlanSourceOwner {
		if owners, err := ownersGave(current); err != nil || owners {
			return owners, err
		}
	}
	if OnNextChange(issue) {
		return false, nil
	}
	for _, version := range slices.Backward(inForce) {
		if owners, err := ownersGave(version); err != nil || owners {
			return owners, err
		}
	}
	return false, nil
}

// RetroHeldParents is every issue of issues in the workflow held before its retro or its merge, in
// key order: its task held for its children (HoldForChildren), or its saved retro or merge start
// waiting on them (a ChildrenWait of a terminal start, childwait.TerminalPhase). They are the
// parents whose open Dispatch children and resting roots ReadLineFacts reads, and whose three holds
// it puts together (LineFacts.RetroHolds), which the held word children_before_retro names
// (HeldReasonOf) and the admission pass releases a saved start by. A pass with none reads nothing
// for them.
func RetroHeldParents(issues []Issue) []string {
	var keys []string
	for _, issue := range issues {
		if InWorkflow(issue) && (HeldForChildren(issue) || issue.WaitsOnChildren() && childwait.TerminalPhase(string(issue.ChildrenWait.Start))) {
			keys = append(keys, issue.Key)
		}
	}
	slices.Sort(keys)
	return keys
}

// waitsOf is the entries of waits whose parent is one of parents, in a map of their own.
func waitsOf(waits map[string]ChildWait, parents []string) map[string]ChildWait {
	picked := make(map[string]ChildWait, len(parents))
	for _, parent := range parents {
		if wait, open := waits[parent]; open {
			picked[parent] = wait
		}
	}
	return picked
}

// OpenChildWaits is the open Dispatch children that hold the phase starts of each parent of
// children, the mirror's rows under each (Store.DispatchChildren), by parent key: each child
// judged by the daemon's own record of it (judgeChildren), and one child left out
// (withoutHeldUnderAccepted). It is the engine's judgement of one parent's open children
// (workflow's childrenOpen: the guard on every phase start, the sign-off's hold and the refusal of
// a parent in awaiting_children), the same judgement the admission pass makes of every started
// parent (readChildWaits). A parent with none has no entry. issues are the records the parents are
// read in — one parent's tree — and above the records above them that the cycle walk crosses
// (LineFacts.Parents), nil for none.
func OpenChildWaits(ctx context.Context, tx pgx.Tx, store Store, project string, issues []Issue, children map[string][]DispatchIssueRow,
	above map[string]Issue,
) (map[string]ChildWait, error) {
	pass := &passChain{issues: issues, above: above}
	waits, records, err := judgeChildren(ctx, tx, store, project, pass, children)
	if err != nil {
		return nil, err
	}
	return withoutHeldUnderAccepted(waits, records, pass), nil
}

// withoutHeldUnderAccepted is waits, the open children of started parents, with one child left
// out of each, and a parent left with none dropped: a child of the parent's own tree that the
// daemon holds at admitted under an accepted ancestor (HeldUnderAccepted). That child starts
// nothing while the ancestor stands in retro or merging (AcceptedPhase), so a parent held on it
// would wait on the daemon's own hold and not on work; the sign-off of a parent in accepting
// leaves it out for the same reason (WorkBeneath, through OpenBeneath). records are the children's
// records the waits were judged by (judgeChildren), and pass the chain of the pass (passChain):
// the records the parents are read in and the records above them that the cycle walk crosses. It
// changes waits in place and returns it.
func withoutHeldUnderAccepted(waits map[string]ChildWait, records map[string]Issue, pass *passChain) map[string]ChildWait {
	if len(waits) == 0 {
		return waits
	}
	parents, chain := pass.own(), pass.chain()
	for key, wait := range waits {
		tree := parents[key].Tree
		open := make([]OpenChild, 0, len(wait.Open))
		for _, child := range wait.Open {
			if found, recorded := records[child.Key]; recorded && found.Tree == tree && HeldUnderAccepted(found, chain) {
				continue
			}
			open = append(open, child)
		}
		if len(open) == 0 {
			delete(waits, key)
			continue
		}
		waits[key] = ChildWait{Parent: key, Open: open}
	}
	return waits
}

// ChildOpen says whether one Dispatch child of a parent still holds that parent's phase starts:
// its own first phase (childWaits) and, once its phases started, every later one
// (LineFacts.StartedParentWaits). childWaits first leaves out each child that closedByRecord
// closes. The close wait (workflow.Engine.openChildren) is its other reader: it reads ChildOpen
// without closedByRecord, for the parent's close (CloseFacts.OpenChildren). It is read over two
// sources and no others: the status Dispatch shows the child in, and the daemon's own record of
// the child, nil when it has never recorded one, as for every child of another project.
// childWaits reads that status from the daemon's mirror of Dispatch's issues, and the close wait
// reads it from its newest stored read of Dispatch (CloseFacts.Read).
//
//	| Dispatch status of the child       | daemon record of the child                                         | open? |
//	| ---------------------------------- | ------------------------------------------------------------------ | ----- |
//	| done                               | any                                                                | no    |
//	| icebox                             | any                                                                | no    |
//	| any                                | a tree of its own that has left the workflow                       | no    |
//	| todo, newer than the record        | a member with committed done (ClosedMemberTodo)                    | yes   |
//	| todo, not newer                    | committed done                                                     | no    |
//	| any other sequenced status         | committed done, Dispatch's close echo not applied yet              | no    |
//	| a newer status in the workflow     | committed done, Dispatch's close echo applied                      | yes   |
//	| backlog or triage, or not newer    | committed done, Dispatch's close echo applied                      | no    |
//	| backlog                            | none                                                               | yes   |
//	| backlog                            | one whose phase is done or whose status left the workflow          | no    |
//	| triage                             | none                                                               | yes   |
//	| triage                             | one that left the workflow                                         | no    |
//	| todo, in_progress, testing, …      | none, or one that is no tree of its own                            | yes   |
//
// A child the architect has filed and not released yet — backlog or triage, with no record of its
// own — is open, because it is work of the parent that has still to happen: the parent's wait
// therefore begins at its gate's opening, before the design-approved turn releases the wave. The
// same two statuses on a child some tree of the daemon records are the opposite case, a child a
// tree ran and parked or finished, which holds nothing. Which tree recorded it does not come into
// it: a parked child holds nothing wherever it was parked, and reading it as open because another
// tree parked it would hold its parent on work no tree will do.
//
// A descendant that has become a tree of its own — handed over, or recorded under its own key as
// its tree's root — is read by its own record whatever Dispatch shows: its run belongs to that
// tree now, and it is open exactly while it is in the workflow there.
//
// For every other recorded child, a committed done counts before Dispatch echoes the daemon's
// close. The record's Status is what the daemon committed. DispatchStatus and LastDispatchSeq
// are the last Dispatch observation that the record applied. When the record applies Dispatch's
// echo of the close (the close echo), DispatchStatus is done. The echo of a phase status the
// daemon wrote before the close, applied after it, leaves the committed done in place
// (workflow's echoUnderClose).
//
// Until the record applies the close echo, a newer mirrored phase status proves no reopen. It can
// be the echo of a status that the daemon wrote before the close, such as testing at the entry to
// verifying. The daemon keeps no sequence for its own done write. So only a sequence past the
// applied close echo shows such a status that came after the close. A reopen in this interval
// holds the parent when the record applies it. It also holds the parent when the record applies
// the close echo and the mirror shows the reopen at a newer sequence.
//
// A newer todo is no phase echo, and it holds the parent whatever Dispatch status the record last
// applied (ClosedMemberTodo). To distinguish a stale marked next-change todo from a genuine newer
// todo, the controller reads the issue's event log outside intake transactions.
// It rechecks the current record in the tick's transaction (workflow's keepStaleTodo).
// A consumed source or an exact write identity proving the next change ended before the close
// lets the record keep done. A daemon actor alone proves nothing: rerun_child also writes an
// unmarked todo. The turn records a proven stale reading with the committed done kept, so the row
// is no longer newer than the record and holds nothing at this pass or any later one.
//
// After the close echo, a mirror row past the record's sequence (Issue.Behind) at a status in the
// workflow reopens the child. It holds the parent before its event reaches the record. A newer
// backlog or triage parks the child, as these statuses park a recorded child that left the
// workflow, so it holds nothing. An unsequenced close-read child list cannot show that an open
// status is stale, so it keeps the status rules below.
//
// An unknown status is otherwise open. The safe reading of a status this daemon does not know is
// that the child still has work in it; a wait costs a pass, and starting a parent too early costs
// its children's merges.
func ChildOpen(child DispatchIssueRow, recorded *Issue) bool {
	switch child.Status {
	case "done", "icebox":
		return false
	}
	// A child whose own close waits in verifying has merged its work, which is on the base already, so
	// the parent's first phase and its sign-off wait for it no longer (D10). The parent's close is the
	// same for a child that is a tree of its own: it waits for that child's work to land and not for
	// its checks, which belong to its own tree and root (D10). A child that is a member of the
	// parent's tree is beneath it, and the root's close waits for it in verifying too, through the
	// issues beneath (OpenBeneath), not here.
	if recorded != nil && recorded.Phase == phase.Verifying {
		return false
	}
	if recorded != nil && (recorded.HandedOverFrom != "" || claim.IsTreeRoot(recorded.Key, recorded.Tree)) {
		return InWorkflow(*recorded)
	}
	if recorded != nil && recorded.Status == DoneStatus && child.Seq > 0 {
		if child.Status == "todo" {
			return ClosedMemberTodo(*recorded, child.Status, child.Seq)
		}
		return recorded.DispatchStatus == DoneStatus && recorded.Behind(child.Seq) && !OutOfWorkflow(child.Status)
	}
	switch child.Status {
	case "backlog", "triage":
		return recorded == nil || InWorkflow(*recorded)
	default:
		return true
	}
}

// closedByRecord says whether the daemon's own record of a child closes it before ChildOpen reads
// the status that the mirror shows (childWaits). The record closes a child whose own status is out
// of the workflow (OutOfWorkflow): the daemon's own close writes done, and a park writes backlog.
// The record's phase alone does not close the child. Once the record applies a person's move of a
// closed child back to a status in the workflow, the record can still stand at phase done, and
// that child is reopened. So the record does not close that child, and ChildOpen judges it.
//
// The mirror can lag the daemon's own close of a child and still show an active status. That
// close changes neither the record's Dispatch status (Issue.DispatchStatus) nor its sequence
// (Issue.LastDispatchSeq). A mirror row that is ahead of the record (Issue.Behind) and shows
// another status can be a reopen that intake has not applied yet. The boot listing or the
// controller tick's re-read can write such a row before intake applies the event. So the record
// does not close that child either, and ChildOpen judges it. A row ahead of the record with the
// same status carries no newer status, so the record still closes the child, but for a newer todo
// of a closed member (ClosedMemberTodo): a person can move the child away and back to the todo the
// record last applied, and only the controller turn's read of the event log can tell that reopen
// from the record's own todo, so ChildOpen judges that row too.
func closedByRecord(row DispatchIssueRow, child *Issue) bool {
	return child != nil && OutOfWorkflow(child.Status) && !ClosedMemberTodo(*child, row.Status, row.Seq) &&
		!(child.Behind(row.Seq) && row.Status != child.DispatchStatus)
}

// ClosedMemberTodo says whether status and seq, a reading of Dispatch, show todo of recorded at a
// sequence past its record (Issue.Behind), where recorded is a member of its tree, neither handed
// over nor its own tree's root, whose committed status is done. Such a reading holds the member's
// parent (ChildOpen, closedByRecord) until the record takes it. The controller turn reads the
// issue's event log for that reading (the daemon's sourceTodoReadings).
// The workflow can record it with committed done kept when the newest status change is already
// applied, or an exact identity proves the issue's own stale next-change todo (keepStaleTodo).
func ClosedMemberTodo(recorded Issue, status string, seq int64) bool {
	return status == "todo" && recorded.Status == DoneStatus && recorded.HandedOverFrom == "" &&
		!claim.IsTreeRoot(recorded.Key, recorded.Tree) && recorded.Behind(seq)
}

// childWaits is the children-first judgement of one admission pass: for each parent of children,
// the open Dispatch children under it (closedByRecord, then ChildOpen), by parent key. A parent
// with none has no entry, so the map is exactly the set of issues whose own first phase waits.
// children is what the mirror says hangs under each parent (Store.DispatchChildren) and pass the
// records the pass already holds (passChain.own) with the chain it walks.
//
// Nothing here is stored. The wait ends when every open child is released and leaves the
// workflow, is closed, is moved to icebox, is moved to another parent, or is moved out from
// under its parent to no parent at all — Dispatch reports the last two the same way, as the
// issue's parent now, and the copy takes both from the first reading that shows them at a higher
// sequence than the parent it holds (Store.PutDispatchIssue). Each of those is a change to a row
// of the copy or to a record that the next pass reads. A flag would have to be cleared by
// whichever of them happened, and a missed clear would hold a parent for ever; a judgement made
// again each pass costs one pass when a row of the copy is stale, and the boot listing and the
// controller tick both read Dispatch again and write each value a newer reading shows.
//
// The wait is only as complete as the mirror is. A child in backlog or triage that the daemon has
// never recorded reaches the mirror only from a read of Dispatch — the boot listing, and the
// controller tick's re-read, which lists the children of each such parent in every project —
// because the daemon consumes the events of its own project's issues and such a child has none
// it has applied; a child of another project has none it ever applies. So a daemon that has not
// read since the child was filed does not see it, and the children-first wait is complete only
// from the first such read after the child exists.
//
// The chain is the pass's one chain (passChain): its own records and the records of the issues
// over them that the pass leaves out (LineFacts.Parents), so that the cycle's own walk of the
// parent chain crosses an ancestor already done, read here exactly as the line reads it.
func childWaits(pass *passChain, children map[string][]DispatchIssueRow, records map[string]Issue) map[string]ChildWait {
	own, chain := pass.own(), pass.chain()
	waits := make(map[string]ChildWait, len(children))
	for key, rows := range children {
		parent, recorded := own[key]
		if !recorded {
			continue
		}
		var open []OpenChild
		for _, row := range rows {
			var child *Issue
			if found, ok := records[row.Key]; ok {
				child = &found
			} else if found, ok := own[row.Key]; ok {
				child = &found
			}
			if closedByRecord(row, child) || !ChildOpen(row, child) {
				continue
			}
			open = append(open, OpenChild{Key: row.Key, Status: row.Status, Released: child != nil && InWorkflow(*child),
				Cycle: cycleAncestor(row, parent, chain)})
		}
		if len(open) > 0 {
			waits[key] = ChildWait{Parent: key, Open: open}
		}
	}
	return waits
}

// cycleAncestor is the issue a Dispatch blocked_by link of child names that stands above child
// on its own parent chain — its parent itself, or one above that, up to the tree's own root —
// and is not finished, and "" when no link does. Such a link is a cycle: the child waits for an
// issue that is waiting for the child, and neither can ever start. The chain is the one every
// rule that reads "above" walks (Ancestors), over the records the pass already holds, so a gap
// in it is crossed here exactly as AcceptedAncestor crosses one.
//
// A link to an ancestor already done holds nothing — a blocker is a wait until that issue is
// done (blockers.Unfinished), and this one is — so it is no cycle and is not named: the child
// waits for nothing and its parent waits only for the child. The ancestor's own record is what
// says so, which this walk has in hand.
//
// The daemon names a cycle and does nothing else. Taking the link off is a decision about what
// the work depends on, which is a person's to make, and the alternative — the daemon dropping a
// Dispatch link of its own accord — would lose a fact nobody asked it to lose.
func cycleAncestor(child DispatchIssueRow, parent Issue, byKey map[string]Issue) string {
	above := map[string]bool{}
	if parent.Status != DoneStatus {
		above[parent.Key] = true
	}
	for _, ancestor := range Ancestors(parent, byKey) {
		if ancestor.Key != child.Key && ancestor.Status != DoneStatus {
			above[ancestor.Key] = true
		}
	}
	for _, blocker := range child.Blockers {
		if above[blocker] {
			return blocker
		}
	}
	return ""
}

// ChildWaitsOf is the children-first judgement of the pass facts were read for: the open
// Dispatch children of every issue whose first phase has not started (ChildrenFirstCandidates),
// judged (childWaits) from the one read of the children ReadLineFacts judged the started parents
// from (readChildWaits), so the judgement costs the pass no read of its own. It is the caller's
// to hand the line as LineFacts.ChildWaits (blockers.JudgeLine), which the line reads and
// ReadLineFacts leaves empty. Facts ReadLineFacts did not read carry none, which says that
// nothing waits for its children.
func ChildWaitsOf(facts LineFacts) map[string]ChildWait {
	return facts.childrenFirst
}

// judgeChildren is the second read both judgements of a parent's children make — the daemon's
// own record of each child the mirror shows under a parent of children (Store.IssuesOf), one
// query whatever the number of children — and the judgement over them (childWaits), with the
// records each child was judged by, by key, which withoutHeldUnderAccepted reads again for the
// one child it leaves out. No child is no read at all, and no walk of pass, the chain of the pass
// (passChain): the records the parents are read in and the records the cycle walk crosses.
func judgeChildren(ctx context.Context, tx pgx.Tx, store Store, project string, pass *passChain,
	children map[string][]DispatchIssueRow,
) (map[string]ChildWait, map[string]Issue, error) {
	keys := make([]string, 0, len(children))
	for _, rows := range children {
		for _, row := range rows {
			keys = append(keys, row.Key)
		}
	}
	if len(keys) == 0 {
		return map[string]ChildWait{}, nil, nil
	}
	slices.Sort(keys)
	// The daemon's own record of each child is read by key rather than taken from issues, the
	// project's live records: a child that has left the workflow is not among those, in this
	// parent's tree or in any other, and a child the daemon has never recorded is not either,
	// and the two are opposite answers — the first holds nothing, the second is work nobody has
	// released yet (ChildOpen). One query, whatever the number of children.
	rows, err := store.IssuesOf(ctx, tx, project, slices.Compact(keys))
	if err != nil {
		return nil, nil, err
	}
	records := byKey(rows)
	return childWaits(pass, children, records), records, nil
}

// ChildWaitRows is the children-first waits as the rows the state's `blocked` and a tick
// controller notice carry. Each waiting parent gives one row naming the open children under it,
// and each cycle among them gives a second row, naming the child and the ancestor its own
// blocked_by link holds it under: the link is a fact about the child, not about the parent, and
// a reader that saw only the parent's row would have no way to tell a child nobody has released
// from one that can never be released at all. The architect's notice says the same two things in
// words (ChildCycleReason). They are built from the judgement the line is held by, so what a
// reader sees is what the decider decided.
func ChildWaitRows(waits map[string]ChildWait) []BlockedIssue {
	rows := make([]BlockedIssue, 0, len(waits))
	for parent, wait := range waits {
		by := make([]string, 0, len(wait.Open))
		for _, child := range wait.Open {
			by = append(by, child.Key)
			if child.Cycle != "" {
				rows = append(rows, BlockedIssue{Issue: child.Key, BlockedBy: []string{child.Cycle}})
			}
		}
		rows = append(rows, BlockedIssue{Issue: parent, BlockedBy: by})
	}
	slices.SortFunc(rows, func(a, b BlockedIssue) int { return strings.Compare(a.Issue, b.Issue) })
	return rows
}
