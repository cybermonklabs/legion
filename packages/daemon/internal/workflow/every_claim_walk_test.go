package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// TestEveryWalkOfAnIssuesClaimsReachesASecondClaimOfARole checks that a walk this package owns over
// an issue's claims reaches a second claim of one role, not the role's own token alone: two claims
// of one issue can hold one role (record.WorkerClaim), a keyed agent `…-implementer-2` beside the
// role's own claim. Each row stores an issue's role's own claim and a second agent's and asserts the
// walk names the second claim in the row it builds, read back as the executor reads it
// (record.SuperviseRequest.ClaimOf).
//
// This package's rows are Engine.suspend (a suspend row per claim of the role, claimTargets), the
// admission pass's retire_task (StopForChildren names the step worker's claim) and step_stop
// (stopTask names the stopped step's worker). A row's control narrows that walk's read of the claim
// to the role's own token.
func TestEveryWalkOfAnIssuesClaimsReachesASecondClaimOfARole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reach func(t *testing.T)
	}{
		{"Engine.suspend names the second claim of a role in a suspend row", suspendReachesSecondClaim},
		{"the retire_task of the admission pass names the second claim that works the step", retireTaskReachesSecondClaim},
		{"step_stop names the second claim that works the stopped step", stepStopReachesSecondClaim},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.reach(t) })
	}
}

// walkSecondAgent is the token of a keyed agent of role on issue, the role name with a `-2` suffix
// (claim.AgentToken): a second claim of the role beside its own token (record.WorkerClaim).
func walkSecondAgent(t *testing.T, issue string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.AgentToken("legion", issue, claim.Agent(string(role)+"-2"))
	if err != nil {
		t.Fatalf("second-agent token of %s %s: %v", issue, role, err)
	}
	return token
}

// rowNamesClaim is whether a supervise row of op queued for issue names want, the claim it acts on
// (record.SuperviseRequest.ClaimOf, as the executor reads it).
func rowNamesClaim(t *testing.T, pool *pgxpool.Pool, issue, op string, want claim.Token) bool {
	t.Helper()
	for _, req := range superviseRowsOf(t, pool, issue, op) {
		token, err := req.ClaimOf("legion", issue)
		if err == nil && token == want {
			return true
		}
	}
	return false
}

// suspendReachesSecondClaim seeds an issue whose implementer role holds two stored claims — the
// role's own and a keyed agent's — and checks that Engine.suspend enqueues a suspend row naming the
// second claim (claimTargets reaches every stored claim of the role). A suspend narrowed to the
// role's own token would name it in no row, and the second claim would run on.
func suspendReachesSecondClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	engine := New(record.NewStore(), Config{Project: "LEGION"}, nil)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Title: "Workflow", Tree: "LEGION-208", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	own := claim.Token(treeRoleToken(t, issue.Key, claim.RoleImplementer))
	second := walkSecondAgent(t, issue.Key, claim.RoleImplementer)
	for _, token := range []claim.Token{own, second} {
		if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', $2, $3, 'implementer', 1, '', '', 'suspended', 0, 0, 0, 0)`, string(token), issue.Tree, issue.Key); err != nil {
			t.Fatalf("seed the claim %s: %v", token, err)
		}
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return engine.store.PutIssue(ctx, tx, issue)
	}); err != nil {
		t.Fatalf("write the issue: %v", err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return engine.suspend(ctx, tx, issue, claim.RoleImplementer, "the issue's pod stops")
	}); err != nil {
		t.Fatalf("suspend the implementer of %s: %v", issue.Key, err)
	}
	if !rowNamesClaim(t, pool, issue.Key, "suspend", second) {
		t.Fatalf("no suspend row of %s names the second claim %s: Engine.suspend must reach every claim of the role", issue.Key, second)
	}
}

// retireTaskReachesSecondClaim seeds a root in implementing with an open Dispatch child, whose
// implementer step a keyed agent works (its phases row names the claim), and checks that the
// admission pass's stop (StopForChildren) enqueues a retire_task row naming that claim. A read
// narrowed to the role's own token would name it in no row, and the keyed agent would run on.
func retireTaskReachesSecondClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRootOf(t, pool, "LEGION-208", phase.Implementing)
	second := walkSecondAgent(t, root.Key, claim.RoleImplementer)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: second,
			StepTask: "a", StepPlace: 1, Entry: 1})
	})
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		moved, err := engine.StopForChildren(ctx, tx, *issue, []record.OpenChild{{Key: "LEGION-209", Status: "todo"}}, nil)
		if err == nil && !moved {
			t.Fatalf("the stop left %s in %s, want it moved to awaiting_children", root.Key, issue.Phase)
		}
		return err
	}); err != nil {
		t.Fatalf("the stop of %s for LEGION-209: %v", root.Key, err)
	}
	if !rowNamesClaim(t, pool, root.Key, "retire_task", second) {
		t.Fatalf("no retire_task row of %s names the second claim %s: the stop must name the claim that works the step", root.Key, second)
	}
}

// stepStopReachesSecondClaim stops a task at testing whose tester step a keyed agent works, and
// checks that stopTask's step_stop names that claim. A read narrowed to the role's own token would
// name it in no row, and the keyed agent's process would run on.
func stepStopReachesSecondClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, "", record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerImplementationReady, "", record.PhaseRow{})
	second := walkSecondAgent(t, root.Key, claim.RoleTester)
	if _, err := pool.Exec(ctx, `update phases set claim = $1 where issue = $2 and role = 'tester'`, string(second), root.Key); err != nil {
		t.Fatalf("name the tester's step for the keyed agent: %v", err)
	}
	if result := applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")); result.Refusal != nil {
		t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
	}
	if !rowNamesClaim(t, pool, root.Key, "step_stop", second) {
		t.Fatalf("no step_stop row of %s names the second claim %s: the stop must name the claim that works the step", root.Key, second)
	}
}
