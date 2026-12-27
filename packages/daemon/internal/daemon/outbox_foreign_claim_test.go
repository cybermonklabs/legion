package daemon

import (
	"cmp"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func agentClaimToken(t *testing.T, issue string, agent claim.Agent) claim.Token {
	t.Helper()
	token, err := claim.AgentToken("legion", issue, agent)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func superviseRowRunner(t *testing.T) (*outbox, *supervisor, *fake.Runtime, record.Issue) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	st := outboxTreeStore(t, pool, issue.Key)
	sup.store = st
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: st, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		now: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	return runner, sup, rt, issue
}

func TestASuperviseRowNamingAClaimOfAnotherProjectIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		row    record.SuperviseRequest
		linger bool
	}{
		{name: "a start", row: record.SuperviseRequest{Op: "start", Role: claim.RoleImplementer, Task: "Build it."}},
		{name: "a left-tree suspend", row: record.SuperviseRequest{Op: "end_session", Role: claim.RoleImplementer, Tree: "LEGION-777", Reason: "left tree"}},
		{name: "a tree_close of its own lingering tree", row: record.SuperviseRequest{Op: "tree_close", Role: claim.RoleImplementer, Linger: 1}, linger: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, sup, rt, issue := superviseRowRunner(t)
			foreign, err := claim.AgentToken("other", issue.Key, "implementer-2")
			if err != nil {
				t.Fatal(err)
			}
			if tc.linger {
				lingered := issue
				until := time.Now().Add(-time.Minute)
				lingered.Phase, lingered.Status, lingered.LingerUntil = phase.Done, "done", &until
				putOutboxIssue(t, runner.pool, runner.records, lingered)
			}
			req := tc.row
			req.Claim, req.Generation, req.Tree = foreign, issue.Generation, cmp.Or(tc.row.Tree, issue.Tree)
			row := mustOutboxRow(t, issue.Key, req, time.Now())
			row.ID = 96
			if err := runner.execute(context.Background(), row); err == nil || !strings.Contains(err.Error(), "not of the daemon's project") {
				t.Errorf("%s naming %s = %v, want it refused as a claim of another project", tc.name, foreign, err)
			}
			if _, found := sup.Machine(foreign); found {
				t.Errorf("%s made the claim %s, want none", tc.name, foreign)
			}
			if spawns, suspends := rt.CallsOf("Spawn"), rt.CallsOf("Stop"); len(spawns) > 0 || len(suspends) > 0 {
				t.Errorf("the runtime was asked %d spawns and %d suspends, want none", len(spawns), len(suspends))
			}
			if tc.linger {
				var started bool
				if err := runner.pool.QueryRow(context.Background(), `select cleanup_started from tree_lifecycles where project = 'legion' and tree = $1`, issue.Key).Scan(&started); err != nil {
					t.Fatalf("read the tree lifecycle of %s: %v", issue.Key, err)
				}
				if started {
					t.Errorf("the refused tree_close reserved the tree's cleanup, want none: supervise reads the claim before reservedTreeClose reserves it")
				}
			}
		})
	}
}
