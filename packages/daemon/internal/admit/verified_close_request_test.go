package admit

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A person's request for new work on a closed issue starts the issue's next change only where the
// issue is a root that stands at the close Dispatch verified (ClosedOnChecksAt;
// record.Issue.VerifiedClosedRoot, workflow.Engine.StartRequestedChange), and admission starts it
// only on a todo that carries the issue worker's reopen context. Any other closed issue, a root or a
// child of a running tree, with or without a verified close, is re-admitted at its next generation,
// a child in its parent's tree, and no next change starts for it (INFRA-3570's Verification
// #v-new-work). A todo without the reopen context leaves a root with a verified close at that close.
//
// Each row takes the person's todo as the event Dispatch commits, read as the issue worker reads it;
// where that read finds a reopen of a root, the row attaches the context the worker attaches. The
// reopened root with a verified close is the control that shows the test sees a next change.
// Admission has no free slot, so each row shows the fact's own decision (a root given a slot would
// move on to in_progress).
func TestARequestOnAClosedIssueStartsANextChangeOnlyWhereItsCloseWasVerified(t *testing.T) {
	t.Parallel()
	const parent = "LEGION-7301"
	type outcome struct {
		phase         phase.Phase
		status        string
		tree          string
		parent        string
		generation    uint64
		readmitted    uint64
		nextChange    uint64
		nextChanges   int
		verifiedClose bool
	}
	for _, tc := range []struct {
		name          string
		key           string
		child         bool
		verifiedClose bool
		notReopen     bool
		want          outcome
	}{
		{
			name: "a closed root with no verified close", key: "LEGION-7302",
			want: outcome{phase: phase.Admitted, status: "todo", tree: "LEGION-7302", generation: 4, readmitted: 4},
		},
		{
			name: "a closed child of a running tree with no verified close", key: "LEGION-7303", child: true,
			want: outcome{phase: phase.Admitted, status: "todo", tree: parent, parent: strconv.Quote(parent), generation: 4, readmitted: 4},
		},
		{
			name: "a closed child of a running tree with a verified close", key: "LEGION-7306", child: true, verifiedClose: true,
			want: outcome{phase: phase.Admitted, status: "todo", tree: parent, parent: strconv.Quote(parent), generation: 4, readmitted: 4, verifiedClose: true},
		},
		{
			name: "a closed root with a verified close starts one next change", key: "LEGION-7304", verifiedClose: true,
			want: outcome{phase: phase.Admitted, status: "todo", tree: "LEGION-7304", generation: 4, readmitted: 4, nextChange: 4, nextChanges: 1, verifiedClose: true},
		},
		{
			name: "a todo without the reopen context leaves a closed root with a verified close at that close", key: "LEGION-7305", verifiedClose: true, notReopen: true,
			want: outcome{phase: phase.Done, status: record.DoneStatus, tree: "LEGION-7305", generation: 3, verifiedClose: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := quiet(t, 0)
			closed := record.Issue{
				Key: tc.key, Tree: tc.key, Project: testProject, Title: tc.key, Rank: "B", HandedOver: true,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Phase: phase.Done, Generation: 3, Status: record.DoneStatus, DispatchStatus: record.DoneStatus, LastDispatchSeq: 15,
			}
			eventParent := "null"
			if tc.child {
				seedSlottedInPhase(t, pool, testProject, parent, "A", phase.Implementing, func(root *record.Issue) {
					root.Generation, root.LastDispatchSeq = 3, 10
				})
				closed.Tree, closed.Parent = parent, record.ParentOf(parent)
				eventParent = strconv.Quote(parent)
			}
			if tc.verifiedClose {
				closed.ClosedOnChecksAt = new(fixedNow)
			}
			putIssue(t, pool, closed)

			changed := `"status","closed_at"`
			if tc.notReopen {
				changed = `"status"`
			}
			event := json.RawMessage(fmt.Sprintf(`{
				"id":118,"seq":18,"type":"issue.updated","issue_key":%[1]q,"notify":true,
				"actor":{"kind":"user","id":"alice"},
				"payload":{"key":%[1]q,"status":"todo","title":%[1]q,"rank":"B","labels":["legion"],"parent":%[2]s,
					"resolved_repo":"acme/widgets","changed":[%[3]s]}
			}`, tc.key, eventParent, changed))
			ctx := context.Background()
			hint := intake.IssueHint{Issue: tc.key, Revision: 18, Event: 118, Kind: "issue.updated", Lifecycle: true}
			change, fact, err := intake.ReadTaskIssueLifecycle(ctx, func(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
				if key != hint.Issue || id != hint.Event {
					t.Fatalf("read event %d of %s, want event %d of %s", id, key, hint.Event, hint.Issue)
				}
				return event, true, nil
			}, hint)
			if err != nil || change.Reopened == tc.notReopen || fact.Key != tc.key || fact.Status != "todo" {
				t.Fatalf("read the person's todo on %s: change=%+v, fact=%+v, err=%v; want a todo of %s, a reopen %t", tc.key, change, fact, err, tc.key, !tc.notReopen)
			}
			if change.Reopened && fact.Parent == "" {
				ctx = intake.WithTaskRootReopen(ctx, fact.Key, fact.Seq)
			}
			if _, err := applyRankedFact(t, ctx, pool, "dispatch", intake.DispatchEventID(hint.Event), fact, admission.engine, admission); err != nil {
				t.Fatalf("apply the person's todo on %s: %v", tc.key, err)
			}

			got := issue(t, pool, tc.key)
			gotOutcome := outcome{
				phase: got.Phase, status: got.Status, tree: got.Tree, generation: got.Generation, readmitted: got.ReadmittedGeneration,
				nextChange: got.NextChange, nextChanges: got.NextChanges, verifiedClose: got.ClosedOnChecksAt != nil,
			}
			if got.Parent != nil {
				gotOutcome.parent = strconv.Quote(*got.Parent)
			}
			t.Logf("%s after the person's todo: %+v", tc.key, gotOutcome)
			if gotOutcome != tc.want {
				t.Fatalf("%s after the person's todo = %+v; want %+v", tc.key, gotOutcome, tc.want)
			}
		})
	}
}
