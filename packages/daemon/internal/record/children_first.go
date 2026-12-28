package record

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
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
	byKey := make(map[string]Issue, len(pass.issues))
	for _, issue := range pass.issues {
		byKey[issue.Key] = issue
	}
	return waitsOf(waits, candidates, byKey), waitsOf(waits, parents, byKey), nil
}

func waitsOf(waits map[string]ChildWait, parents []string, issues map[string]Issue) map[string]ChildWait {
	picked := make(map[string]ChildWait, len(parents))
	for _, parent := range parents {
		wait, open := waits[parent]
		if !open {
			continue
		}
		recorded := issues[parent]
		var owner string
		if recorded.ChildrenWait != nil {
			owner = recorded.ChildrenWait.Owner.String()
		}
		if wait.Open = HoldingChildren(recorded, owner, wait.Open); len(wait.Open) > 0 {
			picked[parent] = wait
		}
	}
	return picked
}

// HoldingChildren is the open children that hold task's work on parent: a child's next change holds
// it only when parent's children wait names that child and is task's own.
func HoldingChildren(parent Issue, task string, open []OpenChild) []OpenChild {
	wait := parent.ChildrenWait
	return slices.DeleteFunc(slices.Clone(open), func(child OpenChild) bool {
		return child.NextChange && (wait == nil || wait.Owner.String() != task || !slices.Contains(wait.Children, child.Key))
	})
}

func OpenChildWaits(ctx context.Context, tx pgx.Tx, store Store, project string, issues []Issue, children map[string][]DispatchIssueRow,
) (map[string]ChildWait, error) {
	return judgeChildren(ctx, tx, store, project, &passChain{issues: issues}, children)
}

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

func ClosedMemberTodo(recorded Issue, status string, seq int64) bool {
	return status == "todo" && recorded.Status == DoneStatus && recorded.HandedOverFrom == "" &&
		!claim.IsTreeRoot(recorded.Key, recorded.Tree) && recorded.Behind(seq)
}

// FinishedMember says whether recorded is a member whose delivery is proven: StartNextChange acted on
// its merge, so it runs the next change that StartNextChange opened (OnNextChange) or has run one
// (NextChanges, the count StartNextChange alone raises, which ReenterChild's fresh record starts at
// zero). A bare done proves nothing, nor do passing attestations. Never a tree root nor a handed-over
// member.
func FinishedMember(recorded Issue) bool {
	if recorded.HandedOverFrom != "" || claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		return false
	}
	return OnNextChange(recorded) || recorded.NextChanges > 0
}

func childWaits(pass *passChain, children map[string][]DispatchIssueRow, records map[string]Issue) map[string]ChildWait {
	return childWaitsWriting(pass, children, records, nil)
}

// childWaitsWriting judges the open children of each parent. A child whose record is out of the
// workflow stays open when the copy of Dispatch shows the status of a write of the daemon's own,
// sent at the reading the record stands on and not recorded yet (writing): the record trails that
// write, and a pass that judged the child by it would judge the parent on the status the write
// replaces.
func childWaitsWriting(pass *passChain, children map[string][]DispatchIssueRow, records map[string]Issue,
	writing map[string][]OwnWriteAsker,
) map[string]ChildWait {
	own := pass.own()
	waits := make(map[string]ChildWait, len(children))
	for key, rows := range children {
		if _, recorded := own[key]; !recorded {
			continue
		}
		var open []OpenChild
		for _, row := range rows {
			child := childRecord(records, own, row.Key)
			if (closedByRecord(row, child) && !trailsOwnWrite(row, child, writing[row.Key])) || !ChildOpen(row, child) {
				continue
			}
			open = append(open, OpenChild{Key: row.Key, Status: row.Status, Released: child != nil && InWorkflow(*child),
				NextChange: child != nil && FinishedMember(*child)})
		}
		if len(open) > 0 {
			waits[key] = ChildWait{Parent: key, Open: open}
		}
	}
	return waits
}

func childRecord(records, own map[string]Issue, key string) *Issue {
	if found, ok := records[key]; ok {
		return &found
	}
	if found, ok := own[key]; ok {
		return &found
	}
	return nil
}

// recordTrailsCopy says that the copy of Dispatch shows a status other than the record's at the
// reading the record stands on. Dispatch shows one status at a reading, so the copy holds a write
// the daemon entered before Dispatch took it.
func recordTrailsCopy(row DispatchIssueRow, child *Issue) bool {
	return child != nil && row.Seq == child.LastDispatchSeq && row.Status != child.DispatchStatus
}

func trailsOwnWrite(row DispatchIssueRow, child *Issue, writes []OwnWriteAsker) bool {
	if !recordTrailsCopy(row, child) {
		return false
	}
	for _, write := range writes {
		if write.ReadingSeq == row.Seq && write.Status == row.Status {
			return true
		}
	}
	return false
}

func ChildWaitsOf(facts LineFacts) map[string]ChildWait {
	return facts.childrenFirst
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
	records := byKey(rows)
	writing, err := ownWritesShown(ctx, tx, store, pass, children, records)
	if err != nil {
		return nil, err
	}
	return childWaitsWriting(pass, children, records, writing), nil
}

// ownWritesShown reads the daemon's own status writes of each child whose record is out of the
// workflow while the copy of Dispatch shows another status at the record's reading.
func ownWritesShown(ctx context.Context, tx pgx.Tx, store Store, pass *passChain, children map[string][]DispatchIssueRow,
	records map[string]Issue,
) (map[string][]OwnWriteAsker, error) {
	own := pass.own()
	var keys []string
	for _, rows := range children {
		for _, row := range rows {
			if child := childRecord(records, own, row.Key); recordTrailsCopy(row, child) && OutOfWorkflow(child.Status) {
				keys = append(keys, row.Key)
			}
		}
	}
	if len(keys) == 0 {
		return nil, nil
	}
	slices.Sort(keys)
	return store.OwnWritesOf(ctx, tx, slices.Compact(keys))
}

func ChildWaitRows(waits map[string]ChildWait) []BlockedIssue {
	rows := make([]BlockedIssue, 0, len(waits))
	for parent, wait := range waits {
		by := make([]string, 0, len(wait.Open))
		for _, child := range wait.Open {
			by = append(by, child.Key)
		}
		rows = append(rows, BlockedIssue{Issue: parent, BlockedBy: by})
	}
	slices.SortFunc(rows, func(a, b BlockedIssue) int { return strings.Compare(a.Issue, b.Issue) })
	return rows
}
