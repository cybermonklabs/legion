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

// FinishedMember says whether recorded is a member that delivered its work: done in its record and in
// phase done, or running a next change it opened after that delivery (OnNextChange); neither a tree
// root nor handed over. A later copy row of such a member is its next change.
func FinishedMember(recorded Issue) bool {
	if recorded.HandedOverFrom != "" || claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		return false
	}
	return recorded.Status == DoneStatus && recorded.Phase == phase.Done || OnNextChange(recorded)
}

func childWaits(pass *passChain, children map[string][]DispatchIssueRow, records map[string]Issue) map[string]ChildWait {
	own := pass.own()
	waits := make(map[string]ChildWait, len(children))
	for key, rows := range children {
		if _, recorded := own[key]; !recorded {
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
				NextChange: child != nil && FinishedMember(*child)})
		}
		if len(open) > 0 {
			waits[key] = ChildWait{Parent: key, Open: open}
		}
	}
	return waits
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
	return childWaits(pass, children, byKey(rows)), nil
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
