package admit

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A person's request for new work on a closed issue starts that issue's next change only where its
// work merged. INFRA-3570's Verification (#v-new-work, v144 and v155) holds two rows of a closed
// issue whose work never merged, a root and a child of a running tree: "A closed issue whose work
// never merged takes today's path, and no next change starts for it." Its negative control: "the
// next change is taken for an issue whose work never merged. The two rows of such an issue must
// fail."
//
// The work merged where Dispatch recorded the issue's verified close (spec R22: "Verified close
// needs delivery under R51"). The daemon keeps that close as ClosedOnChecksAt
// (workflow/engine_dispatch.go), and only a root that stands at it starts a next change
// (record.Issue.VerifiedClosedRoot, workflow.Engine.StartRequestedChange). Today's path is the
// re-admission of the issue at its next generation, a child under its own parent in its own tree.
//
// Each row takes the person's todo as the event Dispatch commits when it reopens an issue (status
// and closed_at change), read as the issue worker reads it (intake.ReadTaskIssueLifecycle). Where
// that read finds a reopen of a root, the row attaches the reopen the worker attaches
// (daemon/task_reconcile.go). The two roots differ only in the verified close; the root whose work
// merged is the control that shows the test sees a next change. Admission has no free slot, so the
// pass that settles the fact admits nothing and each row shows the fact's own decision (a root
// given a slot would move on to in_progress).
func TestARequestOnAClosedIssueStartsANextChangeOnlyWhereItsWorkMerged(t *testing.T) {
	t.Parallel()
	const parent = "LEGION-7301"
	for _, tc := range []struct {
		name   string
		key    string
		child  bool
		merged bool
	}{
		{name: "a closed root whose work never merged", key: "LEGION-7302"},
		{name: "a closed child of a running tree whose work never merged", key: "LEGION-7303", child: true},
		{name: "a closed root whose work merged starts one next change", key: "LEGION-7304", merged: true},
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
				closed.Tree, closed.Parent = parent, new(parent)
				eventParent = fmt.Sprintf("%q", parent)
			}
			if tc.merged {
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
			gotParent := ""
			if got.Parent != nil {
				gotParent = *got.Parent
			}
			t.Logf("%s after the person's todo: phase %s, status %s, tree %s, parent %q, generation %d, re-admitted at generation %d, next change %d, next changes %d",
				tc.key, got.Phase, got.Status, got.Tree, gotParent, got.Generation, got.ReadmittedGeneration, got.NextChange, got.NextChanges)
			if tc.merged {
				if got.NextChange != 4 || got.NextChanges != 1 || got.Generation != 4 {
					t.Fatalf("%s, closed on its checks, after a person's todo = generation %d, next change %d, next changes %d; want one next change at generation 4",
						tc.key, got.Generation, got.NextChange, got.NextChanges)
				}
				return
			}
			if got.NextChange != 0 || got.NextChanges != 0 {
				t.Fatalf("%s, whose work never merged, after a person's todo = next change %d, next changes %d; want no next change",
					tc.key, got.NextChange, got.NextChanges)
			}
			wantTree, wantParent := tc.key, ""
			if tc.child {
				wantTree, wantParent = parent, parent
			}
			if got.Phase != phase.Admitted || got.Generation != 4 || got.ReadmittedGeneration != 4 || got.Status != "todo" || got.Tree != wantTree || gotParent != wantParent {
				t.Fatalf("%s, whose work never merged, after a person's todo = %s/%s at generation %d, re-admitted at generation %d, tree %s, parent %q; want today's path: re-admitted at admitted/todo at generation 4, tree %s, parent %q",
					tc.key, got.Phase, got.Status, got.Generation, got.ReadmittedGeneration, got.Tree, gotParent, wantTree, wantParent)
			}
		})
	}
}
