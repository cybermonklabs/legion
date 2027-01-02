package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
)

// A root's tree cleanup is reserved when the root's linger ends, and it reads where each Sandbox of the tree
// belongs only once the root's claims stop: until then CleanupReservedTree answers a wait, and the outbox row
// tries again, with the same reservation, for as long as a claim takes to stop. A person can move the root back
// to todo in that gap. Its re-admission cancels the hand-over of the root's open child (admit.endTreeGeneration),
// so the child is the root's child again, in the tree the cleanup ends, and the root waits for its slot to open
// that tree again. The cleanup then keeps the Sandboxes of that tree, the child's with its pod and disk and the
// root's own, under the root's tree, and so does the sweep after it. A root that leaves the wait again, or never
// enters it, loses its tree's Sandboxes as before, and a child whose hand-over still holds keeps its Sandbox
// under its own key.
func TestATreeCleanupKeepsTheSandboxesOfARootReopenedBeforeItReadsWhereTheyBelong(t *testing.T) {
	t.Parallel()
	const rootKey, childKey = "LEGION-207", "LEGION-208"
	const rootSandbox, childSandbox = "legion-legion-legion-207", "legion-legion-legion-208"
	for _, row := range []struct {
		name                string
		handedOver          bool
		childStatus         string
		reopened            []string
		rootTree, childTree string
	}{
		{name: "the root is reopened while its cleanup waits for its claims", handedOver: true, childStatus: "todo",
			reopened: []string{"todo"}, rootTree: rootKey, childTree: rootKey},
		{name: "the root is reopened and put back in the backlog", handedOver: true, childStatus: "todo",
			reopened: []string{"todo", "backlog"}},
		{name: "the root stays closed with its child's hand-over pending", handedOver: true, childStatus: "todo", childTree: childKey},
		{name: "the root stays closed after its child closed", childStatus: "done"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(st.Close)
			records := record.NewStore()
			expired := time.Now().Add(-time.Minute)
			parent := rootKey
			root := record.Issue{Key: rootKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: rootKey,
				Title: "root", Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "A", LingerUntil: &expired, LastDispatchSeq: 1}
			childPhase := phase.Implementing
			if row.childStatus == "done" {
				childPhase = phase.Done
			}
			child := record.Issue{Key: childKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: rootKey,
				Parent: &parent, Title: "child", Phase: childPhase, Generation: 1, Status: row.childStatus, DispatchStatus: row.childStatus, Rank: "B", LastDispatchSeq: 1}
			for _, issue := range []record.Issue{root, child} {
				putOutboxIssue(t, pool, records, issue)
			}
			if row.handedOver {
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					return records.PutHandover(ctx, tx, record.Handover{Issue: childKey, Tree: rootKey, Generation: 1})
				}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := st.OpenTreeLifecycle(ctx, "legion", rootKey, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			architect := supervise.Claim{Token: "legion-legion-legion-207-architect", Project: "legion", Tree: rootKey, Issue: rootKey,
				Role: claim.RoleArchitect, State: supervise.StateQueued, Generation: 1}
			if _, err := st.PutClaim(ctx, architect); err != nil {
				t.Fatal(err)
			}
			setArchitect := func(state supervise.ClaimState) {
				t.Helper()
				if _, err := pool.Exec(ctx, `update claims set state = $2 where token = $1`, string(architect.Token), string(state)); err != nil {
					t.Fatal(err)
				}
			}
			setArchitect(supervise.StateWorking)
			lifecycle, reserved, err := st.ReserveWorkflowTreeCleanup(ctx, "legion", rootKey, 1)
			if err != nil || !reserved {
				t.Fatalf("reserve the cleanup of the root's tree = %+v, %t, %v; want it reserved", lifecycle, reserved, err)
			}
			api := newIssueSandboxAPI(issueSandbox(rootSandbox, "sandbox-uid-root", rootKey, rootKey), issueSandbox(childSandbox, "sandbox-uid-child", rootKey, childKey))
			rt := issueSandboxRuntime(t, api, st)

			if err := st.CleanupReservedTree(ctx, "legion", rootKey, lifecycle.Epoch, rt); !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the cleanup while the root's architect still works = %v, want a wait for it to stop", err)
			}
			for _, name := range []string{rootSandbox, childSandbox} {
				if got := api.mode(name); got == "deleted" {
					t.Fatalf("the cleanup that waits for the root's claims deleted Sandbox %s", name)
				}
			}
			for i, status := range row.reopened {
				if i == 0 {
					if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
						return records.CancelTreeHandovers(ctx, tx, rootKey, 1)
					}); err != nil {
						t.Fatal(err)
					}
				}
				reopened := root
				reopened.Phase, reopened.Generation, reopened.TreeGeneration, reopened.HandedOver = phase.Admitted, 2, 2, true
				reopened.Status, reopened.DispatchStatus, reopened.LingerUntil, reopened.LastDispatchSeq = status, status, nil, int64(2+i)
				putOutboxIssue(t, pool, records, reopened)
			}
			setArchitect(supervise.StateQueued)
			if err := st.CleanupReservedTree(ctx, "legion", rootKey, lifecycle.Epoch, rt); err != nil {
				t.Fatalf("the cleanup once the root's architect stopped: %v", err)
			}
			if live, err := st.TreeLive(ctx, "legion", rootKey); err != nil || live {
				t.Fatalf("the root's tree after its cleanup is live = %t, %v; want its cleanup confirmed", live, err)
			}
			want := func(when string) {
				t.Helper()
				for _, s := range []struct{ name, uid, tree string }{
					{rootSandbox, "sandbox-uid-root", row.rootTree}, {childSandbox, "sandbox-uid-child", row.childTree},
				} {
					mode, uid, disk, tree := api.mode(s.name), api.uid(s.name), api.disk(s.name), api.label(s.name, "legion.dev/tree")
					switch {
					case s.tree == "" && (mode != "deleted" || disk):
						t.Fatalf("Sandbox %s after %s is %s in tree %q (disk %t), want it deleted with its disk", s.name, when, mode, tree, disk)
					case s.tree != "" && (mode == "deleted" || uid != s.uid || !disk || tree != s.tree):
						t.Fatalf("Sandbox %s after %s is %s, uid %q, in tree %q (disk %t); want uid %s kept with its disk in tree %s",
							s.name, when, mode, uid, tree, disk, s.uid, s.tree)
					}
				}
			}
			want("the cleanup")
			swept, err := sandbox.New(ctx, sandboxRESTConfig(api.url), issueSandboxOptions(t, st, quietLogger()))
			if err != nil {
				t.Fatal(err)
			}
			if err := swept.ReconcileOrphans(ctx, nil, 0); err != nil {
				t.Fatal(err)
			}
			want("the sweep after the cleanup")
		})
	}
}
