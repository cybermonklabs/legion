package admit

import (
	"context"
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
// (record.Issue.VerifiedClosedRoot, workflow.Engine.StartRequestedChange). Each row takes the
// person's todo as Dispatch's event, decoded as intake decodes it; a root's todo carries the
// reopen that the issue worker attaches to every reopened root (daemon/task_reconcile.go), so the
// verified close alone tells the rows apart. The root whose work merged is the control that shows
// the test sees a next change.
//
// The fault it catches is a next change taken for work that never merged: drop the verified close
// from VerifiedClosedRoot and StartRequestedChange, and the never-merged root starts one.
func TestARequestOnAClosedIssueStartsANextChangeOnlyWhereItsWorkMerged(t *testing.T) {
	t.Parallel()
	const parent = "LEGION-RUNNING"
	for _, tc := range []struct {
		name       string
		key        string
		child      bool
		merged     bool
		nextChange uint64
	}{
		{name: "a closed root whose work never merged", key: "LEGION-NEVER-ROOT"},
		{name: "a closed child of a running tree whose work never merged", key: "LEGION-NEVER-CHILD", child: true},
		{name: "a closed root whose work merged starts one next change", key: "LEGION-MERGED-ROOT", merged: true, nextChange: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := quiet(t, 2)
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

			event := fmt.Sprintf(`{
				"id":118,"seq":18,"type":"issue.updated","issue_key":%[1]q,"notify":true,
				"actor":{"kind":"user","id":"alice"},
				"payload":{"key":%[1]q,"status":"todo","title":%[1]q,"rank":"B","labels":["legion"],"parent":%[2]s,
					"resolved_repo":"acme/widgets","changed":["status"]}
			}`, tc.key, eventParent)
			fact, unread, err := intake.DecodeDispatchEvent(testProject, tc.key, []byte(event))
			if err != nil || fact == nil || len(unread) != 0 {
				t.Fatalf("decode the person's todo on %s: fact=%+v, unread=%v, err=%v", tc.key, fact, unread, err)
			}
			ctx := context.Background()
			if !tc.child {
				ctx = intake.WithTaskRootReopen(ctx, tc.key, 18)
			}
			if _, err := applyRankedFact(t, ctx, pool, "dispatch", "dispatch-118", fact, admission.engine, admission); err != nil {
				t.Fatalf("apply the person's todo on %s: %v", tc.key, err)
			}

			got := issue(t, pool, tc.key)
			t.Logf("%s after the person's todo: phase %s, status %s, generation %d, re-admitted at generation %d, next change %d, next changes %d",
				tc.key, got.Phase, got.Status, got.Generation, got.ReadmittedGeneration, got.NextChange, got.NextChanges)
			if tc.merged {
				if got.NextChange != tc.nextChange || got.NextChanges != 1 || got.Generation != tc.nextChange {
					t.Fatalf("%s, closed on its checks, after a person's todo = generation %d, next change %d, next changes %d; want one next change at generation %d",
						tc.key, got.Generation, got.NextChange, got.NextChanges, tc.nextChange)
				}
				return
			}
			if got.NextChange != 0 || got.NextChanges != 0 {
				t.Fatalf("%s, whose work never merged, after a person's todo = next change %d, next changes %d; want no next change",
					tc.key, got.NextChange, got.NextChanges)
			}
			if !tc.child && (got.Generation != 4 || got.ReadmittedGeneration != 4 || got.Status != "todo") {
				t.Fatalf("%s, whose work never merged, after a person's todo = %s at generation %d, re-admitted at generation %d; want today's path, its re-admission at todo, generation 4",
					tc.key, got.Status, got.Generation, got.ReadmittedGeneration)
			}
		})
	}
}
