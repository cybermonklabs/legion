package projection

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The clause a root waiting in the line for its tree to be opened reads where the operator holds
// that tree, written out here rather than read from operatorHoldsItsTree, so a changed clause
// fails this test.
const operatorHoldClause = " The operator holds its tree: an operator spawn opened that tree under this root's key and its cleanup has not confirmed, so the promotion passes over it until the operator's close of that tree confirms its cleanup."

// A root waiting in the line whose tree the operator opened under its key (an operator spawn of a
// tree architect, api's spawn) is passed over by every admission pass until the operator's close
// of that tree confirms its cleanup (treelifecycle.ErrAuthorityHeld, record.PassedOperatorTree),
// so its served `waitingLine.reason`, the daemon's reason on the record of a waiting issue that
// the controller reads, names that hold after the sentence of its place (dispatch://INFRA-6532,
// t-queued-root). The same holds while the operator's close has reserved that tree's cleanup and it
// has not confirmed: the operator holds the tree still (treelifecycle.Lifecycle.HeldByOperator),
// though admission then records the reservation (record.PassedTreeCleanup). The three controls
// stand in the same line, each read word for word: a root whose workflow tree's cleanup is
// reserved, which the promotion passes over for that cleanup, a root whose operator tree's cleanup
// confirmed, which nothing holds, and a plain root waiting for room, each of which reads the
// sentence it read before the clause existed. Each root keeps its place and its kind in the line.
// The reason is read off the served state under each of the renderers its fill picks (Project): a
// line Dispatch's decision ranks (waitingLineReason) and a line whose Dispatch serves no
// delivery-rank route (fallbackLineReason).
func TestARootTheOperatorHoldsNamesTheOperatorsHoldInItsWaitingReason(t *testing.T) {
	const operatorRoot, closingRoot, reservedRoot, confirmedRoot, plainRoot = "LEGION-500", "LEGION-505", "LEGION-510", "LEGION-515", "LEGION-520"
	line := []string{operatorRoot, closingRoot, reservedRoot, confirmedRoot, plainRoot}
	ranked := record.RankState{Decision: &record.RankDecision{
		Project: "LEGION", Setting: record.PriorityFirst, ReadAt: projectedAt,
		Bands: []record.RankBand{{Band: "none", Starting: line}},
		First: operatorRoot, Waiting: line,
	}}
	noRoute := record.RankState{Unread: &record.RankUnread{Reason: record.RankReasonNoRoute, Since: projectedAt}}
	placed := func(place string) string {
		return "It has not started. It has no priority, so it waits after every issue at P0 to P3. " +
			"It is " + place + " of 5 issues with no priority that have not started, in Dispatch's delivery rank."
	}
	const fallback = "Dispatch serves no delivery-rank route, so the line takes the order before the reader release: " +
		"priority first, then the work that came back, then new starts by board rank."
	for _, tc := range []struct {
		name string
		rank record.RankState
		want map[string]string
	}{
		{"a line Dispatch's decision ranks", ranked, map[string]string{
			operatorRoot: placed("1st") + operatorHoldClause, closingRoot: placed("2nd") + operatorHoldClause,
			reservedRoot: placed("3rd"), confirmedRoot: placed("4th"), plainRoot: placed("5th")}},
		{"a line whose Dispatch serves no delivery-rank route", noRoute, map[string]string{
			operatorRoot: fallback + operatorHoldClause, closingRoot: fallback + operatorHoldClause,
			reservedRoot: fallback, confirmedRoot: fallback, plainRoot: fallback}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issues := make([]record.Issue, 0, len(line))
			for _, key := range line {
				issues = append(issues, treeRoot(key, "todo", phase.Admitted))
			}
			store := projectionStore{
				issues: issues,
				// The operator's tree stands open; the closing one's close reserved its cleanup,
				// which has not confirmed, so the operator holds it still (HeldByOperator) while
				// admission meets the reservation first and records tree_cleanup; the reserved
				// tree is the workflow's, whose cleanup is reserved; and the confirmed one is the
				// operator's tree whose cleanup confirmed, which holds nothing.
				heldLifecycles: map[string]treelifecycle.Lifecycle{
					operatorRoot:  {Epoch: 1, Authority: treelifecycle.AuthorityOperator},
					closingRoot:   {Epoch: 1, Authority: treelifecycle.AuthorityOperator, CleanupStarted: true},
					reservedRoot:  {Epoch: 1, Authority: treelifecycle.AuthorityWorkflow, CleanupStarted: true},
					confirmedRoot: {Epoch: 1, Authority: treelifecycle.AuthorityOperator, CleanupStarted: true, CleanupConfirmedAt: projectedAt.Add(-time.Minute)},
				},
				rank: tc.rank,
			}
			got, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
			if err != nil {
				t.Fatalf("Project: %v", err)
			}
			if !reflect.DeepEqual(got.Admission.Waiting, line) {
				t.Fatalf("admission.waiting = %v, want %v: each root keeps its place in the line", got.Admission.Waiting, line)
			}
			for _, key := range line {
				view := got.Issues[key].WaitingLine
				if view == nil {
					t.Fatalf("%s stands in %v and carries no waitingLine", key, got.Admission.Waiting)
				}
				if view.Kind != record.LineQueuedRoot.String() {
					t.Errorf("%s stands in the line as %q, want a queued root, as before", key, view.Kind)
				}
				if view.Reason != tc.want[key] {
					t.Errorf("the reason of %s = %q, want %q", key, view.Reason, tc.want[key])
				}
			}
		})
	}
}
