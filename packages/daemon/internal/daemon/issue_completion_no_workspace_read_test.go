package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// An issue that completes takes its pod away whatever the pod's workspace holds. Here the workspace
// has unpushed commits and uncommitted changes, both visible to any reader that asks, and the close
// still cleans the tree up at once: it reads neither the agent's unpushed work nor the pod's
// workspace through its launcher, and nothing of the workspace holds the cleanup back.
func TestAnIssueCompletionCleansUpItsDirtyPodWithoutReadingItsWorkspace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208",
		Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
	putOutboxIssue(t, pool, records, root)
	trees := outboxTreeStore(t, pool, root.Key)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = trees
	runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, trees: trees, tokens: outboxTokens{},
		project: "legion", stateDir: t.TempDir(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	token := mustClaimToken(t, root.Key, claim.RoleImplementer)
	machine := launchedClaimAs(t, sup, root.Key, root.Key, claim.RoleImplementer, "ses-implementer", token)
	held, _ := sup.deps.Conns.(*fake.Conns).Conn(token)
	conn := held.(*fake.Conn)
	conn.SetUnpushedWork(runtime.UnpushedWork{Commits: 3, WorkingCopyChanged: true})
	rt.ScriptWorkspaceWork(root.Key, runtime.WorkspaceWork{Count: 3, Changed: true})

	until := time.Now().Add(-time.Minute)
	root.Phase, root.Status, root.LingerUntil = phase.Done, "done", &until
	putOutboxIssue(t, pool, records, root)
	closeRow := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "tree_close", Tree: root.Key, Role: claim.RoleImplementer, Claim: token, Generation: 1, Linger: 1}, time.Now())
	if err := runner.execute(ctx, closeRow); err != nil {
		t.Fatalf("the completed issue's tree_close over a dirty workspace = %v, want the pod cleaned up at once", err)
	}

	if got := machine.Claim().State; got != supervise.StateQueued {
		t.Fatalf("the implementer after the close = %s, want retired: the close reached its claim", got)
	}
	if cleanups := rt.CallsOf("CleanupTree"); len(cleanups) != 1 || cleanups[0].Tree != root.Key {
		t.Fatalf("the close cleaned up trees %+v, want the tree %s once", cleanups, root.Key)
	}
	if live, err := trees.TreeLive(ctx, "legion", root.Key); err != nil || live {
		t.Fatalf("the tree after the close: live %t, %v; want its cleanup confirmed, held by nothing in the workspace", live, err)
	}
	if direct, launcher, pod := len(conn.UnpushedReads()), len(rt.CallsOf("WorkspaceWork")), len(rt.CallsOf("PodWorkspaceWork")); direct+launcher+pod != 0 {
		t.Fatalf("the close read the workspace: %d unpushed-work reads through the agent, %d workspace reads through the launcher for the agent, %d for the pod; want none",
			direct, launcher, pod)
	}
}
