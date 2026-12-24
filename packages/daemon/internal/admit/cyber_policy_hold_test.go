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

func TestTheRepairStartsAWorkerAnEarlierDaemonHeldForCyberPolicy(t *testing.T) {
	t.Parallel()
	const root, member = "LEGION-240", "LEGION-241"
	failed := func(t *testing.T, heldFor string) *pgxpool.Pool {
		t.Helper()
		pool := migratedPool(t)
		seedSlotRepairRow(t, pool, slotRepairRow{root: root, key: member, stands: phase.Testing, generation: 1,
			state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByDaemon, taskGeneration: 1, confirmed: true})
		failWorkerClaim(t, pool, member, claim.RoleTester, heldFor)
		return pool
	}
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
