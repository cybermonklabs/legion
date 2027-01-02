package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestAStartOfARetiredRoleAfterARestartRetriesItsClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	openTree(t, pool, "LEGION", issue.Tree)
	holdSlot(t, pool, issue.Key)
	seedHistory(t, pool, false)
	st := outboxTreeStore(t, pool)
	token := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	if _, err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateQueued, Session: "ses-implementer", SessionFile: "/tmp/implementer.jsonl",
		Failure: "kept failure", FailureCause: supervise.CauseDied}); err != nil {
		t.Fatalf("store the retired implementer: %v", err)
	}

	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	if _, ok := sup.Machine(token); ok {
		t.Fatalf("the new supervisor already holds the queued claim %s", token)
	}
	stored, found, err := st.ClaimOfProject(ctx, "legion", token)
	if err != nil || !found || stored.Failure != "kept failure" {
		t.Fatalf("stored queued claim before start = %+v, found=%t err=%v", stored, found, err)
	}
	trace := &claimsTrace{}
	traced := tracedStore(t, pool.Config().ConnString(), trace)
	sup.store = traced
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: traced,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now,
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
			},
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
		Role: claim.RoleImplementer, Generation: issue.Generation, Phase: issue.Phase, Task: "Implement it.", NeedsSlot: true}, time.Now()))

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the start row: %v", err)
	}
	restored, ok := sup.Machine(token)
	if !ok {
		t.Fatalf("the start did not load %s", token)
	}
	testwait.Returns(t, "the restored machine's decisions in flight to end", restored.Wait)
	if got := restored.Claim(); got.State == supervise.StateQueued || got.Session != "ses-implementer" {
		t.Errorf("the implementer after the start is %s on session %q, want it retried on its kept session", got.State, got.Session)
	}
	if resumed := resumesOf(rt, token); len(resumed) != 1 {
		t.Errorf("the start resumed the kept session %d times, want once", len(resumed))
	}
	if every := projectReads(claimsReads(t, trace.since(0))); len(every) != 0 {
		t.Errorf("the start read every claim of the project: %v", every)
	}
}
