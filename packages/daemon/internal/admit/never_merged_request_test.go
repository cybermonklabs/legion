package admit

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// A person's request for new work on a closed issue starts that issue's next change only where
// Dispatch verified its close. INFRA-3570's Verification #v-new-work: "A closed issue whose work
// never merged takes today's path, and no next change starts for it", for a root and for a child
// of a running tree.
//
// The verified close decides, not a merge: the daemon keeps Dispatch's verified close as
// ClosedOnChecksAt, and only a root that stands at it starts a next change
// (record.Issue.VerifiedClosedRoot, workflow.Engine.StartRequestedChange). Today's path is the
// re-admission of the issue at its next generation, a child under its own parent in its own tree.
//
// Each row takes the person's todo as the event Dispatch commits when it reopens an issue, read as
// the issue worker reads it; a root's reopen gets the context the worker attaches. The two roots
// differ only in the verified close, and the root with a verified close is the control that shows
// the test sees a next change. Admission has no free slot, so each row shows the fact's own
// decision (a root given a slot would move on to in_progress).
func TestARequestOnAClosedIssueStartsANextChangeOnlyWhereItsCloseWasVerified(t *testing.T) {
	t.Parallel()
	const parent = "LEGION-7301"
	for _, tc := range []struct {
		name          string
		key           string
		child         bool
		verifiedClose bool
	}{
		{name: "a closed root with no verified close", key: "LEGION-7302"},
		{name: "a closed child of a running tree with no verified close", key: "LEGION-7303", child: true},
		{name: "a closed root with a verified close starts one next change", key: "LEGION-7304", verifiedClose: true},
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
				eventParent = fmt.Sprintf("%q", parent)
			}
			if tc.verifiedClose {
				closed.ClosedOnChecksAt = new(fixedNow)
			}
			putIssue(t, pool, closed)

			event := json.RawMessage(fmt.Sprintf(`{
				"id":118,"seq":18,"type":"issue.updated","issue_key":%[1]q,"notify":true,
				"actor":{"kind":"user","id":"alice"},
				"payload":{"key":%[1]q,"status":"todo","title":%[1]q,"rank":"B","labels":["legion"],"parent":%[2]s,
					"resolved_repo":"acme/widgets","changed":["status","closed_at"]}
			}`, tc.key, eventParent))
			ctx := context.Background()
			hint := intake.IssueHint{Issue: tc.key, Revision: 18, Event: 118, Kind: "issue.updated", Lifecycle: true}
			change, fact, err := intake.ReadTaskIssueLifecycle(ctx, func(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
				if key != hint.Issue || id != hint.Event {
					t.Fatalf("read event %d of %s, want event %d of %s", id, key, hint.Event, hint.Issue)
				}
				return event, true, nil
			}, hint)
			if err != nil || !change.Reopened || fact.Key != tc.key || fact.Status != "todo" {
				t.Fatalf("read the person's todo on %s: change=%+v, fact=%+v, err=%v; want Dispatch's reopen of %s", tc.key, change, fact, err, tc.key)
			}
			if fact.Parent == "" {
				ctx = intake.WithTaskRootReopen(ctx, fact.Key, fact.Seq)
			}
			if _, err := applyRankedFact(t, ctx, pool, "dispatch", intake.DispatchEventID(hint.Event), fact, admission.engine, admission); err != nil {
				t.Fatalf("apply the person's todo on %s: %v", tc.key, err)
			}

			got := issue(t, pool, tc.key)
			gotParent := deref(got.Parent)
			t.Logf("%s after the person's todo: phase %s, status %s, tree %s, parent %q, generation %d, re-admitted at generation %d, next change %d, next changes %d",
				tc.key, got.Phase, got.Status, got.Tree, gotParent, got.Generation, got.ReadmittedGeneration, got.NextChange, got.NextChanges)
			if tc.verifiedClose {
				if got.NextChange != 4 || got.NextChanges != 1 {
					t.Fatalf("%s, with a verified close, after a person's todo = next change %d, next changes %d; want one next change at generation 4",
						tc.key, got.NextChange, got.NextChanges)
				}
			} else if got.NextChange != 0 || got.NextChanges != 0 {
				t.Fatalf("%s, with no verified close, after a person's todo = next change %d, next changes %d; want no next change",
					tc.key, got.NextChange, got.NextChanges)
			}
			wantTree, wantParent := tc.key, ""
			if tc.child {
				wantTree, wantParent = parent, parent
			}
			if got.Phase != phase.Admitted || got.Generation != 4 || got.ReadmittedGeneration != 4 || got.Status != "todo" || got.Tree != wantTree || gotParent != wantParent {
				t.Fatalf("%s after a person's todo = %s/%s at generation %d, re-admitted at generation %d, tree %s, parent %q; want admitted/todo at generation 4, re-admitted at generation 4, tree %s, parent %q",
					tc.key, got.Phase, got.Status, got.Generation, got.ReadmittedGeneration, got.Tree, gotParent, wantTree, wantParent)
			}
		})
	}
}
