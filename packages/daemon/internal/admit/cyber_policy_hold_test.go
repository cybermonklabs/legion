package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// failWorkerClaim records the claim of role on key failed under `provider_error` with heldFor in
// claims.held_for, the row an earlier daemon wrote for a claim it held for OpenAI's cyber-policy
// refusal (migration 20261125223008_claim_held_for) where heldFor is `cyber_policy`.
func failWorkerClaim(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, heldFor string) {
	t.Helper()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, key, role)
	if err != nil {
		t.Fatal(err)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := tx.Exec(context.Background(), `update claims set state = 'failed', suspended_by = '', failure_cause = 'provider_error',
			failure = 'a provider error that cannot clear ended this claim''s turn', held_for = $2 where token = $1`, string(token), heldFor); err != nil {
			t.Fatalf("fail the %s of %s: %v", role, key, err)
		}
	})
}

// Admission's repair of a slot whose worker has no task (resumeSlottedWorkers) starts a phase
// worker an earlier daemon held for OpenAI's cyber-policy refusal as it starts any worker failed
// for a provider error that cannot clear: one rule holds for every fallback
// (dispatch://LINUX-2296/comment/7ff463a6-225f-4e14-9e4b-3f213e7eff98), and no hold is left in
// the daemon. The row carries held_for `cyber_policy`, as a release before migration
// 20261205174728_release_cyber_policy_holds wrote it after a rollback past that migration; this
// release reads no held_for. The control is the same fixture with held_for empty.
func TestTheRepairStartsAWorkerAnEarlierDaemonHeldForCyberPolicy(t *testing.T) {
	const root, member = "LEGION-240", "LEGION-241"
	failed := func(t *testing.T, heldFor string) *pgxpool.Pool {
		t.Helper()
		pool := migratedPool(t)
		seedSlotRepairRow(t, pool, slotRepairRow{root: root, key: member, stands: phase.Testing, generation: 1,
			state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByDaemon, taskGeneration: 1, confirmed: true})
		failWorkerClaim(t, pool, member, claim.RoleTester, heldFor)
		return pool
	}
	// A todo of an issue nobody handed to Legion drives the pass and promotes nothing, applied
	// through the mirror as the daemon applies it, whose write of the issue's row is the record the
	// pass runs for (a fact that writes nothing runs none). So the repair is the one thing the pass
	// can write for the member.
	elsewhere := intake.DispatchIssue{Key: "LEGION-900", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated",
		Status: "todo", Title: "an issue of another team", Rank: "Z"}
	pass := func(pool *pgxpool.Pool) {
		admission := quiet(t, 1)
		applyMirrored(t, pool, admission, "dispatch-1", elsewhere, admission.engine)
	}

	for _, heldFor := range []string{"cyber_policy", ""} {
		pool := failed(t, heldFor)
		pass(pool)
		if got := startsOf(t, pool, member); len(got) != 1 {
			t.Fatalf("the tester of %s failed under provider_error with held_for %q has the start rows %+v, want the repair's one",
				member, heldFor, got)
		}
	}
}

// The controller's restart of a stuck tree is its set_status of todo on the root, in Legion's work,
// whose architect claim failed (R20 of dispatch://INFRA-3320, in place of the release before's
// backlog and then todo on the root, which re-admitted it): it writes no status and opens no new
// run, and starts that claim again as `legion claims retry` does (workflow's
// retryFailedArchitect). An architect an earlier daemon held for OpenAI's cyber-policy refusal is
// restarted so as any failed architect: the controller restarts the tree as for any stuck tree and
// needs to know nothing of the hold. The root is the Dispatch chain's, an issue the copy shows
// under no parent, and its architect the claim of its own key.
func TestTheRestartOfATreeStartsItsRootArchitectAndOpensNoRun(t *testing.T) {
	const root = "LEGION-250"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedSlottedInPhase(t, pool, testProject, root, "A", phase.Implementing, nil)
	putWorkerClaim(t, pool, root, root, claim.RoleArchitect, 1, supervise.StateFailed, "")
	failWorkerClaim(t, pool, root, claim.RoleArchitect, "cyber_policy")
	if starts := roleStarts(t, pool, root, claim.RoleArchitect); len(starts) != 0 {
		t.Fatalf("the architect starts of %s before the controller's todo = %+v, want none: the todo's is the one this case reads", root, starts)
	}

	applyAsTheDaemon(t, pool, admission, "api", "set-status", intake.StatusCall{Op: intake.SetStatusCall,
		Issues: []intake.StatusCallIssue{{Key: root, Status: "todo"}}}, admission.engine)

	starts := roleStarts(t, pool, root, claim.RoleArchitect)
	if len(starts) != 1 || starts[0].Generation != 1 || starts[0].Phase != "" {
		t.Fatalf("the architect starts of %s after the controller's todo = %+v, want one of generation 1 and no phase", root, starts)
	}
	if got := issue(t, pool, root); got.Generation != 1 || got.Phase != phase.Implementing {
		t.Fatalf("%s after the controller's todo stands in %s at generation %d, want implementing at 1: the todo restarts its architect and opens no run", root, got.Phase, got.Generation)
	}
}
