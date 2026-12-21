package record

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// OpenChildren is each Dispatch child of parent that still holds its close: the rows the daemon's
// mirror of Dispatch's issues shows under parent (Store.DispatchChildren), each judged with the
// daemon's own record of the child (closedByRecord, then ChildOpen), in the mirror's order. A
// child that runs as a tree of its own is open while it is in the workflow there, and a child
// filed and never released is open until it is closed or in icebox. It is close_root's judgement
// of a root that has started no phase (workflow's closeRootRefusal). The daemon's record of each
// child is read by key rather than taken from parent's tree, since a child that has left the
// workflow and a child the daemon has never recorded are opposite answers: the first holds
// nothing, the second is work nobody has released yet.
func OpenChildren(ctx context.Context, tx pgx.Tx, store Store, project string, parent Issue) ([]OpenChild, error) {
	mirrored, err := store.DispatchChildren(ctx, tx, []string{parent.Key})
	if err != nil {
		return nil, err
	}
	rows := mirrored[parent.Key]
	if len(rows) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(rows))
	for _, row := range rows {
		keys = append(keys, row.Key)
	}
	slices.Sort(keys)
	recorded, err := store.IssuesOf(ctx, tx, project, slices.Compact(keys))
	if err != nil {
		return nil, err
	}
	records := byKey(recorded)
	var open []OpenChild
	for _, row := range rows {
		var child *Issue
		if found, ok := records[row.Key]; ok {
			child = &found
		}
		if !childHoldsClose(row, child) {
			continue
		}
		open = append(open, OpenChild{Key: row.Key, Status: row.Status})
	}
	return open, nil
}

// childHoldsClose is OpenChildren's judgement of one row of the mirror's children with the
// daemon's own record of that child, nil where it records none: the record closes it first
// (closedByRecord), then the status the mirror shows decides (ChildOpen).
func childHoldsClose(row DispatchIssueRow, child *Issue) bool {
	return !closedByRecord(row, child) && ChildOpen(row, child)
}

// ClosableRoots is the key of every tree root of issues whose close close_root judges over its
// open Dispatch children (OpenChildren): one that has started no phase (phase.Admitted or
// phase.AwaitingPerson), that Dispatch still shows in the workflow, and whose tree runs (TreeRuns,
// over the facts' lifecycles and gates), sorted. A child the architect files under such a root
// reaches the mirror from a reading of Dispatch alone, so these are the parents whose children the
// controller tick reads (blockers.WaitedOn). A root still waiting in the line has no architect to
// file a child or to close it, so the tick reads nothing for it.
func ClosableRoots(issues []Issue, facts LineFacts) []string {
	var keys []string
	for _, issue := range issues {
		if !claim.IsTreeRoot(issue.Key, issue.Tree) || !InWorkflow(issue) {
			continue
		}
		if (issue.Phase == phase.Admitted || issue.Phase == phase.AwaitingPerson) &&
			TreeRuns(issue, facts.Lifecycles[issue.Key], facts.Gates[issue.Key]) {
			keys = append(keys, issue.Key)
		}
	}
	slices.Sort(keys)
	return keys
}

// ChildOpen says whether one Dispatch child of a parent still holds that parent's close. Its
// readers are close_root's refusal (OpenChildren), which first leaves out each child that
// closedByRecord closes, and the close wait (workflow.Engine.openChildren), which reads ChildOpen
// without closedByRecord, for the parent's close in verifying (CloseFacts.OpenChildren). It is
// read over two sources and no others: the status Dispatch shows the child in, and the daemon's
// own record of the child, nil when it has never recorded one, as for every child of another
// project. OpenChildren reads that status from the daemon's mirror of Dispatch's issues, and the
// close wait reads it from its newest stored read of Dispatch (CloseFacts.Read).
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
// own — is open, because it is work of the parent that has still to happen. The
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
// that the child still has work in it; a parent closed too early loses its children's work.
func ChildOpen(child DispatchIssueRow, recorded *Issue) bool {
	switch child.Status {
	case "done", "icebox":
		return false
	}
	// A child whose own close waits in verifying has merged its work, which is on the base already, so
	// the parent waits for it no longer (D10). The parent's close is the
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
// the status that the mirror shows (OpenChildren). The record closes a child whose own status is out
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
