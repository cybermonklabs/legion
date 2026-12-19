package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// The merge of a task's own pull request into the branch of an issue above it, a parent or an
// ancestor, is its task's merge and records it so; a merge into the branch of any other issue,
// and any merge of a pull request that is not its task's own into another issue's branch, is no
// merge of the issue. Every merge into another issue's branch keeps that decision, which the
// path of its production check follows (stackedMergePath).
func TestTheBaseMergeStep(t *testing.T) {
	t.Parallel()
	const parent, grandparent, sibling = "ACME-1", "ACME-0", "ACME-3"
	above := []string{parent, grandparent}
	for _, tc := range []struct {
		name  string
		state baseMergeState
		event baseMergeEvent
		row   mergedRow
		take  mergeTake
	}{
		{"own into no issue's branch", baseMergeState{Own: true, Above: above}, baseMergeEvent{}, mergedRow{AsOwn: true}, takeTaskMerge},
		{"own into its parent's branch", baseMergeState{Own: true, Above: above}, baseMergeEvent{BaseIssue: parent}, mergedRow{IntoIssueBase: true, AsOwn: true}, takeTaskMerge},
		{"own into an ancestor's branch", baseMergeState{Own: true, Above: above}, baseMergeEvent{BaseIssue: grandparent}, mergedRow{IntoIssueBase: true, AsOwn: true}, takeTaskMerge},
		{"own into a sibling's branch", baseMergeState{Own: true, Above: above}, baseMergeEvent{BaseIssue: sibling}, mergedRow{IntoIssueBase: true}, takeNoMerge},
		{"a root's own into another issue's branch", baseMergeState{Own: true}, baseMergeEvent{BaseIssue: sibling}, mergedRow{IntoIssueBase: true}, takeNoMerge},
		{"not own into no issue's branch", baseMergeState{Above: above}, baseMergeEvent{}, mergedRow{}, takeSetMerge},
		{"not own into its parent's branch", baseMergeState{Above: above}, baseMergeEvent{BaseIssue: parent}, mergedRow{IntoIssueBase: true}, takeNoMerge},
		{"not own into a sibling's branch", baseMergeState{Above: above}, baseMergeEvent{BaseIssue: sibling}, mergedRow{IntoIssueBase: true}, takeNoMerge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			row, take := baseMergeStep(tc.state, tc.event)
			if row != tc.row || take != tc.take {
				t.Fatalf("baseMergeStep(%+v, %+v) = %+v, %d; want %+v, %d", tc.state, tc.event, row, take, tc.row, tc.take)
			}
		})
	}
}

// The production check of a merge into another issue's branch follows its path: where a later
// merge carried the change on, a done issue's check and the check at the read in verifying open on
// that merge, while an issue that waits in verifying is asked the read that opens it; where a
// branch is still owed, its wait is recorded; and an issue that owes no check, or a path that
// cannot be followed, changes nothing.
func TestTheStackedCheckStep(t *testing.T) {
	t.Parallel()
	after := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	carried := stackedCheckPath{carrier: &record.PullRequest{Number: 41, MergeSHA: "merge-41"}}
	waits := stackedCheckPath{waitFor: "legion/ACME-1", after: after}
	opens, asks := stackedCheck{SetWait: true, Open: true}, stackedCheck{SetWait: true, Read: true}
	waited := stackedCheck{SetWait: true, WaitFor: "legion/ACME-1", After: after}
	for _, tc := range []struct {
		name     string
		standing stackedStanding
		path     stackedCheckPath
		want     stackedCheck
	}{
		{"owed no check, carried", stackedNotOwed, carried, stackedCheck{}},
		{"owed no check, waiting", stackedNotOwed, waits, stackedCheck{}},
		{"at the opening, carried", stackedAtOpening, carried, opens},
		{"at the opening, waiting", stackedAtOpening, waits, waited},
		{"at the opening, no path", stackedAtOpening, stackedCheckPath{}, stackedCheck{}},
		{"in verifying, carried", stackedInVerifying, carried, asks},
		{"in verifying, waiting", stackedInVerifying, waits, waited},
		{"in verifying, no path", stackedInVerifying, stackedCheckPath{}, stackedCheck{}},
		{"done, carried", stackedDone, carried, opens},
		{"done, waiting", stackedDone, waits, waited},
		{"done, no path", stackedDone, stackedCheckPath{}, stackedCheck{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := stackedCheckStep(tc.standing, tc.path); got != tc.want {
				t.Fatalf("stackedCheckStep(%d, %+v) = %+v, want %+v", tc.standing, tc.path, got, tc.want)
			}
		})
	}
}
