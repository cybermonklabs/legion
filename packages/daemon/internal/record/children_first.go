package record

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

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

func OpenChildHolds(p phase.Phase) bool {
	switch p {
	case phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing, phase.Step, phase.Accepting:
		return true
	}
	return false
}

func readChildWaits(ctx context.Context, tx pgx.Tx, store Store, project string, facts LineFacts,
	pass *passChain,
) (childrenFirst, started map[string]ChildWait, err error) {
	candidates := ChildrenFirstCandidates(pass.issues, facts.Gates)
	parents := StartedParents(pass.issues, facts.Owed)
	all := slices.Concat(candidates, parents)
	slices.Sort(all)
	children, err := store.DispatchChildren(ctx, tx, slices.Compact(all))
	if err != nil {
		return nil, nil, err
	}
	waits, err := judgeChildren(ctx, tx, store, project, pass, children)
	if err != nil {
		return nil, nil, err
	}
	return waitsOf(waits, candidates), waitsOf(waits, parents), nil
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

func OpenChildWaits(ctx context.Context, tx pgx.Tx, store Store, project string, issues []Issue, children map[string][]DispatchIssueRow,
	above map[string]Issue,
) (map[string]ChildWait, error) {
	pass := &passChain{issues: issues, above: above}
	return judgeChildren(ctx, tx, store, project, pass, children)
}

// ChildOpen judges work waits, not final close. A stop holds the child's work, not its parent's.
func ChildOpen(child DispatchIssueRow, recorded *Issue) bool {
	switch child.Status {
	case "done", "icebox":
		return false
	}
	if recorded != nil && (recorded.Phase == phase.Verifying || recorded.StoppedBy != "") {
		return false
	}
	if recorded != nil && (recorded.HandedOverFrom != "" || claim.IsTreeRoot(recorded.Key, recorded.Tree)) {
		return InWorkflow(*recorded)
	}
	// A child the daemon closed on its checks has finished its work, and the daemon no longer
	// commits done itself: its status stays at the phase it ended in until Dispatch's close
	// arrives. Its parent is not held through that interval, unless the record has taken the child
	// back into its work, or a row the record has not applied takes it back.
	if recorded != nil && ClosedByItsRecord(*recorded) && child.Seq > 0 {
		if backInItsWork(*recorded) {
			return true
		}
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

// ChildOpenForClose says whether a child holds its parent's close: each child that Dispatch shows at
// a status but done does, as Dispatch's parent rule counts it, whatever work this daemon holds for
// the child. Dispatch has no cancelled status: a cancel is done with a reason. The mirror's row says
// what Dispatch shows unless the record took a newer Dispatch event than the row carries; a row read
// with no sequence is Dispatch's own answer.
func ChildOpenForClose(child DispatchIssueRow, recorded *Issue) bool {
	return ChildShownStatus(child, recorded) != DoneStatus
}

func ChildShownStatus(child DispatchIssueRow, recorded *Issue) string {
	if recorded != nil && child.Seq > 0 && child.Seq < recorded.LastDispatchSeq {
		return recorded.DispatchStatus
	}
	return child.Status
}

// StopShownStatus is the status Dispatch shows for an issue a stop may reach, by the newest Dispatch
// observation of it: the blockers mirror's row against the record's own, by the rule of
// ChildShownStatus. With neither, the record's own status stands in.
func StopShownStatus(recorded Issue, mirrored *DispatchIssueRow) string {
	shown := recorded.DispatchStatus
	if mirrored != nil && mirrored.Status != "" {
		shown = ChildShownStatus(*mirrored, &recorded)
	}
	if shown == "" {
		shown = recorded.Status
	}
	return shown
}

func closedByRecord(row DispatchIssueRow, child *Issue) bool {
	return child != nil && OutOfWorkflow(child.Status) && !ClosedMemberTodo(*child, row.Status, row.Seq) &&
		!(child.Behind(row.Seq) && row.Status != child.DispatchStatus)
}

// ClosedByItsRecord states the record of an issue that has finished its work: the daemon committed
// done itself, or it closed the issue on its checks and keeps the status the issue ended in until
// Dispatch's close arrives. ChildOpen's arm for such a child, ClosedMemberTodo and the listing
// gates of the daemon read this one condition, since a recorded status of done no longer says on
// its own that the daemon finished with the issue.
func ClosedByItsRecord(recorded Issue) bool {
	return recorded.Status == DoneStatus || recorded.Phase == phase.Done && recorded.ClosedOnChecksAt != nil
}

// backInItsWork states a child the daemon closed on its checks that a move which is not the
// daemon's has since taken back into its work, so that its parent waits for it again. Two things
// must hold:
//
//   - the status the record applied is inside the workflow. The record keeps the phase it ended
//     in until Dispatch's close arrives, so the applied status, not the record's standing, says
//     this: InWorkflow reads a phase-done record as out of the workflow whatever its status;
//   - the stored wait carries a move past the close that was not the daemon's. closeOnChecks
//     stamps the sequence it closed at (StoredWait.ClosedAtSeq), and the workflow's Dispatch-event
//     path stamps StoredWait.PersonMovedAtSeq when it applies a status move whose actor is not the
//     daemon (markPersonMovePastClose). Nothing read here can stand in for that stamp: the status
//     a person's move applies and the status the child ended in are the same word, so sequence and
//     status alone read the daemon's own echo as a person's move, and Issue.MovedAt reads the same
//     way, because an admission pass stamps it for the daemon's listed echo too.
//
// A record whose stored wait carries no close sequence — one written before the close stamped it,
// or one this reader cannot parse — answers false, so such a child reads as closed, which is what
// the rules below it already say. ChildOpen answers a bool, so there is no error to carry out; a
// stored wait that will not parse is read by the writers of close-wait.md, which do report it.
func backInItsWork(recorded Issue) bool {
	if recorded.ClosedOnChecksAt == nil || OutOfWorkflow(recorded.DispatchStatus) {
		return false
	}
	var stored StoredWait
	if len(recorded.CloseWait) == 0 || json.Unmarshal(recorded.CloseWait, &stored) != nil {
		return false
	}
	return stored.ClosedAtSeq > 0 && stored.PersonMovedAtSeq > stored.ClosedAtSeq
}

func ClosedMemberTodo(recorded Issue, status string, seq int64) bool {
	return status == "todo" && ClosedByItsRecord(recorded) && recorded.HandedOverFrom == "" &&
		!claim.IsTreeRoot(recorded.Key, recorded.Tree) && recorded.Behind(seq)
}

func childWaits(pass *passChain, children map[string][]DispatchIssueRow, records map[string]Issue) map[string]ChildWait {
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
				cycle = cycleAncestor(row, parent, pass.chain())
			}
			open = append(open, OpenChild{Key: row.Key, Status: row.Status, Released: child != nil && InWorkflow(*child), Cycle: cycle})
		}
		if len(open) > 0 {
			waits[key] = ChildWait{Parent: key, Open: open}
		}
	}
	return waits
}

func cycleAncestor(child DispatchIssueRow, parent Issue, byKey map[string]Issue) string {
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
		if above[blocker] {
			return blocker
		}
	}
	return ""
}

func ChildWaitsOf(facts LineFacts) map[string]ChildWait {
	return facts.childrenFirst
}

// SuppressImplicitChildWaits prevents open children from creating an issue-wide wait.
// An existing wait still follows its own completion path.
func (facts *LineFacts) SuppressImplicitChildWaits(issue Issue) {
	delete(facts.childrenFirst, issue.Key)
	if !issue.WaitsOnChildren() {
		delete(facts.StartedParentWaits, issue.Key)
	}
}

func judgeChildren(ctx context.Context, tx pgx.Tx, store Store, project string, pass *passChain,
	children map[string][]DispatchIssueRow,
) (map[string]ChildWait, error) {
	keys := make([]string, 0, len(children))
	for _, rows := range children {
		for _, row := range rows {
			keys = append(keys, row.Key)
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
	return childWaits(pass, children, byKey(rows)), nil
}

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
