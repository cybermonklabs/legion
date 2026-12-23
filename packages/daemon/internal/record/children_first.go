package record

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// ChildrenFirstCandidates is every issue of issues whose own first phase has not started yet and
// could: it stands at phase.Admitted, Dispatch still shows it in the workflow, its tree is not
// lingering, and its tree's design gate stands open. Those are the only issues whose first phase
// the children-first rule can hold, so they are the only parents whose Dispatch children this
// judgement reads (readChildWaits). A parent whose phases started is read by StartedParents, since
// an open child holds every later phase start of it too (dispatch://INFRA-3320 R9). The keys come
// out sorted, so one pass reads the same set in the same order whatever order the records arrived
// in.
//
// The open gate is what puts the start of the wait where the spec puts it: at the gate's
// opening, before the architect's design-approved turn releases the wave. Before that opening a
// root's architect is still writing the spec and its own first phase is nothing the line would
// offer a slot to, so a root there waits for nothing and is told nothing; from the opening the
// root and every released member of its tree are issues whose first phase the line does offer a
// slot to, and each of them waits for whatever Dispatch still shows hanging under it.
func ChildrenFirstCandidates(issues []Issue, gates map[string]TreeGate) []string {
	byKey := make(map[string]Issue, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
	}
	keys := make([]string, 0, len(issues))
	for _, issue := range issues {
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

// StartedParents is every issue of issues whose phases have started and whose next phase start an
// open Dispatch child of it holds (dispatch://INFRA-3320 R9): it is in the workflow (InWorkflow)
// and stands in a phase whose start an open child holds (OpenChildHolds) or is held from one
// (StandsAt), owes its worker a start (owed, LineFacts.Owed), or already waits on its children
// (WaitsOnChildren), wherever another task's work puts it beside that wait. Those are the only
// started parents whose Dispatch children are read (readChildWaits). The keys come out sorted, as
// ChildrenFirstCandidates' do.
//
// It is a judgement of its own beside ChildrenFirstCandidates rather than a widening of it, and it
// reads no design gate: the children-first rule waits for an open gate because before it a root's
// first phase is nothing the line would offer a slot to, while a started parent's next start is
// held by an open child whatever its tree's gate reads (R9). Kept apart, a started parent is read
// by no children-first notice (admit's tellChildrenFirst), no children_first held word and no wait
// of a started issue on another issue (LineFacts.Waits, blockers.waitsOf), since all of those read
// LineFacts.ChildWaits.
func StartedParents(issues []Issue, owed map[string]OwedStart) []string {
	keys := make([]string, 0, len(issues))
	for _, issue := range issues {
		if !InWorkflow(issue) {
			continue
		}
		_, owes := owed[issue.Key]
		if at := StandsAt(issue); !OpenChildHolds(at) && at != phase.AwaitingChildren && !owes && !issue.WaitsOnChildren() {
			continue
		}
		keys = append(keys, issue.Key)
	}
	slices.Sort(keys)
	return keys
}

// OpenChildHolds says whether p is a phase whose start an open Dispatch child of the issue holds
// once its phases have started (dispatch://INFRA-3320 R9): planning through accepting, and step,
// where a role the deployment defines works a step of the task between them. The
// issue's first phase is not among the starts it reaches — that start is the admission line's
// (ChildrenFirstCandidates, workflow's StartFirstPhase) — nor retro and merging, which start once
// the daemon has accepted the issue (AcceptedPhase), after its children. The workflow's guard on
// every phase start (workflow's childrenHolding) and this judgement of the started parents
// (StartedParents) both read it, so the admission pass and the engine never disagree about which
// starts an open child holds.
func OpenChildHolds(p phase.Phase) bool {
	switch p {
	case phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing, phase.Step, phase.Accepting:
		return true
	}
	return false
}

func readChildWaits(ctx context.Context, tx pgx.Tx, store Store, project string, held []string, facts LineFacts,
	pass *passChain,
) (childrenFirst, started, retroHeld map[string]ChildWait, err error) {
	candidates := ChildrenFirstCandidates(pass.issues, facts.Gates)
	parents := StartedParents(pass.issues, facts.Owed)
	all := slices.Concat(candidates, parents, held)
	slices.Sort(all)
	children, err := store.DispatchChildren(ctx, tx, slices.Compact(all))
	if err != nil {
		return nil, nil, nil, err
	}
	waits, err := judgeChildren(ctx, tx, store, project, pass, children)
	if err != nil {
		return nil, nil, nil, err
	}
	return waitsOf(waits, candidates), waitsOf(waits, parents), waitsOf(waits, held), nil
}

// RetroHeldParents is every issue of issues in the workflow held before its retro
// (HoldForChildren), in key order: the parents whose open Dispatch children and resting roots
// ReadLineFacts reads, and whose three holds it puts together (LineFacts.RetroHolds), which the
// held word children_before_retro names (HeldReasonOf). A pass with none reads nothing for them.
func RetroHeldParents(issues []Issue) []string {
	var keys []string
	for _, issue := range issues {
		if InWorkflow(issue) && HeldForChildren(issue) {
			keys = append(keys, issue.Key)
		}
	}
	slices.Sort(keys)
	return keys
}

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
// judged by the daemon's own record of it (judgeChildren). It is the engine's judgement of one parent's open children
// (workflow's childrenOpen: the guard on every phase start, the sign-off's hold and the refusal of
// a parent in awaiting_children), the same judgement the admission pass makes of every started
// parent (readChildWaits). A parent with none has no entry. issues are the records the parents are
// read in — one parent's tree — and above the records above them that the cycle walk crosses
// (LineFacts.Parents), nil for none.
func OpenChildWaits(ctx context.Context, tx pgx.Tx, store Store, project string, issues []Issue, children map[string][]DispatchIssueRow,
	above map[string]Issue,
) (map[string]ChildWait, error) {
	pass := &passChain{issues: issues, above: above}
	return judgeChildren(ctx, tx, store, project, pass, children)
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

func childWaits(pass *passChain, children map[string][]DispatchIssueRow, records map[string]Issue, blockers map[string]DispatchIssueRow) map[string]ChildWait {
	own := pass.own()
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
			var cycle string
			if len(row.Blockers) > 0 {
				cycle = cycleAncestor(row, parent, pass.chain(), blockers)
			}
			open = append(open, OpenChild{Key: row.Key, Status: row.Status, Released: child != nil && InWorkflow(*child), Cycle: cycle})
		}
		if len(open) > 0 {
			waits[key] = ChildWait{Parent: key, Open: open}
		}
	}
	return waits
}

func cycleAncestor(child DispatchIssueRow, parent Issue, byKey map[string]Issue, blockers map[string]DispatchIssueRow) string {
	if len(child.Blockers) == 0 {
		return ""
	}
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
		if !above[blocker] || child.Accepted[blocker] != "" {
			continue
		}
		row := blockers[blocker]
		if row.Status == DoneStatus || row.Merge != nil && row.Merge.MergedAt(row.Merge.ReadAt) {
			continue
		}
		return blocker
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

func judgeChildren(ctx context.Context, tx pgx.Tx, store Store, project string, pass *passChain,
	children map[string][]DispatchIssueRow,
) (map[string]ChildWait, error) {
	keys := make([]string, 0, len(children))
	var linked []string
	readMerges := store.BlockerMergesEnabled()
	for _, rows := range children {
		for _, row := range rows {
			keys = append(keys, row.Key)
			if readMerges && len(row.Blockers) != 0 {
				linked = append(linked, row.Key)
			}
		}
	}
	if len(keys) == 0 {
		return map[string]ChildWait{}, nil
	}
	slices.Sort(keys)
	rows, err := store.IssuesOf(ctx, tx, project, slices.Compact(keys))
	if err != nil {
		return nil, err
	}
	var blockers map[string]DispatchIssueRow
	if len(linked) != 0 {
		slices.Sort(linked)
		mirrored, err := store.DispatchIssuesOf(ctx, tx, slices.Compact(linked))
		if err != nil {
			return nil, err
		}
		blockers = make(map[string]DispatchIssueRow, len(mirrored))
		for _, row := range mirrored {
			blockers[row.Key] = row
		}
	}
	return childWaits(pass, children, byKey(rows), blockers), nil
}

// ChildWaitRows is the children-first waits as the rows the state's `blocked` and a tick
// controller notice carry. Each waiting parent gives one row naming the open children under it,
// and each cycle among them gives a second row, naming the child and the ancestor its own
// blocked_by link holds it under, with that ancestor named as the cycle (BlockedIssue.Cycle): the
// link is a fact about the child, not about the parent, and a reader that saw only the parent's
// row, or a child's row that names its blocker alone, would have no way to tell a child nobody has
// released, or one that waits on an issue that will finish, from one that can never be released at
// all. The architect's notice says the same two things in words (ChildCycleReason). They are built
// from the judgement the line is held by, so what a reader sees is what the decider decided.
func ChildWaitRows(waits map[string]ChildWait) []BlockedIssue {
	rows := make([]BlockedIssue, 0, len(waits))
	for parent, wait := range waits {
		by := make([]string, 0, len(wait.Open))
		for _, child := range wait.Open {
			by = append(by, child.Key)
			if child.Cycle != "" {
				rows = append(rows, BlockedIssue{Issue: child.Key, BlockedBy: []string{child.Cycle}, Cycle: child.Cycle})
			}
		}
		rows = append(rows, BlockedIssue{Issue: parent, BlockedBy: by})
	}
	slices.SortFunc(rows, func(a, b BlockedIssue) int { return strings.Compare(a.Issue, b.Issue) })
	return rows
}
