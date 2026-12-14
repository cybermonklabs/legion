package workflow

import (
	"slices"
	"time"
)

// This file holds the rule of a merge into another issue's branch as pure steps: the caller reads
// the state, calls the step and applies its effects in its own transaction.

// baseMergeState is what the rule of a merge's base reads of the merged pull request: whether it is
// its task's own (ownOfTask), and the issues above its issue in its own tree (record.Above).
type baseMergeState struct {
	Own   bool
	Above []string
}

// baseMergeEvent is a merge as its base gives it: BaseIssue is the issue whose recorded pull
// request heads that base (OtherIssueBase), "" for a base that is no other issue's branch.
type baseMergeEvent struct {
	BaseIssue string
}

// mergedRow is what the merge records on its pull request's row: record.PullRequest's
// MergedIntoIssueBase and MergedAsOwn.
type mergedRow struct {
	IntoIssueBase bool
	AsOwn         bool
}

// mergeTake is what the merge handler (merged) does with a merge after its base is judged.
type mergeTake int

const (
	// takeTaskMerge takes the merge as its task's: the merge snapshot, the move toward verifying
	// and the retro beside it.
	takeTaskMerge mergeTake = iota
	// takeSetMerge is the merge of another pull request of the issue's set (mergedNotOwn).
	takeSetMerge
	// takeNoMerge is no merge of the issue: its architect is told (otherIssueBaseReason).
	takeNoMerge
)

// baseMergeStep judges a merge by its base. A task's own merge into the branch of an issue above
// it is its merge, since that issue's own merge carries the change on and its close waits for
// this one; a merge into any other issue's branch is no merge of the issue.
func baseMergeStep(state baseMergeState, merge baseMergeEvent) (mergedRow, mergeTake) {
	row := mergedRow{IntoIssueBase: merge.BaseIssue != ""}
	row.AsOwn = state.Own && (!row.IntoIssueBase || slices.Contains(state.Above, merge.BaseIssue))
	switch {
	case row.IntoIssueBase && !row.AsOwn:
		return row, takeNoMerge
	case !state.Own:
		return row, takeSetMerge
	}
	return row, takeTaskMerge
}

// stackedStanding is where the issue stands when the path of its merge into another issue's
// branch to the default branch (stackedMergePath) is read.
type stackedStanding int

const (
	// stackedNotOwed: no check of the merge is owed yet.
	stackedNotOwed stackedStanding = iota
	// stackedAtOpening: the read in verifying whose terms let the issue's checks open
	// (openCheckAtRead).
	stackedAtOpening
	// stackedInVerifying: a later merge while the issue waits in verifying, where only such a read
	// opens a check.
	stackedInVerifying
	// stackedDone: a later merge after the issue left the workflow done.
	stackedDone
)

// stackedCheck is what the production check of a merge into another issue's branch does once its
// path is read: SetWait records WaitFor and After as the merge's wait, an empty WaitFor ending it;
// Open opens the check on the carrier's merge (carriedMerge); Read asks a fresh read of the
// issue's checks.
type stackedCheck struct {
	SetWait bool
	WaitFor string
	After   time.Time
	Open    bool
	Read    bool
}

// stackedCheckStep is the check of a stacked merge at standing over path. A path with neither a
// carrier nor a branch to wait for leaves the recorded wait as it stands.
func stackedCheckStep(standing stackedStanding, path stackedCheckPath) stackedCheck {
	if standing == stackedNotOwed || path.carrier == nil && path.waitFor == "" {
		return stackedCheck{}
	}
	check := stackedCheck{SetWait: true, WaitFor: path.waitFor, After: path.after}
	if path.carrier == nil {
		return check
	}
	if standing == stackedInVerifying {
		check.Read = true
	} else {
		check.Open = true
	}
	return check
}
