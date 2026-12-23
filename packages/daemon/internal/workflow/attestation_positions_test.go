package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestEngineListedInputMoveDoesNotRestartTester(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"critic", "implementer", "tester"}, agents: []claim.Agent{"critic-c", "impl-c", "test-c"}, needs: []string{"a"}, attests: []string{"a"}, state: record.TaskWaiting})
	f.engine = withDeployment(f.engine)
	key := f.issue.Key
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), f.engine.store
		if _, err := tx.Exec(ctx, `update plan_steps set type = 'review' where issue = $1 and task = 'c' and position = 1`, key); err != nil {
			return err
		}
		return store.MoveTask(ctx, tx, storedTaskID(t, tx, store, key, 1, "c"), stepPlace(1), record.TaskRunning)
	})
	standAsRows(t, f.pool, key)
	onTask(t, f.pool, f.engine, key, "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.start(ctx, tx, s, "critic", record.WaitedStart{}, taskPull{})
	})
	deliverStart(t, f.pool, key, "c", "critic")
	mustTake(t, "C's first critic pass", f.complete("c", "critic", "critic-c", "pass", "critic-first"))
	deliverStart(t, f.pool, key, "c", claim.RoleImplementer)
	mustTake(t, "C's implementation", f.complete("c", claim.RoleImplementer, "impl-c", "", "implementation"))
	deliverStart(t, f.pool, key, "c", claim.RoleTester)
	before := tasksOf(t, f.pool, f.engine, key)["c"]
	critic := taskRoleRun(t, f.pool, f.engine, key, "c", "critic")
	impl := taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleImplementer)
	test := taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleTester)
	stale := completedBy(t, key, claim.RoleTester, "test-c", "c", "pass")
	stale.Entry = test.Entry.Entry
	stale.AttestationRead = &intake.AttestationRead{Task: "c", Position: 3, Entry: stale.Entry,
		Attempt: before.JoinAttempt, Head: stale.Commit, Inputs: map[string]string{"a": "head-a", "c": "head-c"}}
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), f.engine.store
		if err := store.SetPassedHead(ctx, tx, key, 1, "a", "head-a2"); err != nil {
			return err
		}
		return store.SetJoinedHeads(ctx, tx, key, 1, "a", "head-a2", nil)
	})
	result := completeRaw(t, f.pool, f.engine, "stale-tester", stale)
	if result.Refusal == nil || result.Refusal.Code != "ATTESTATION_STALE_READ" || !result.Unspent {
		t.Fatalf("the stale report was not refused unspent: %+v, refusal %+v", result, result.Refusal)
	}
	after := tasksOf(t, f.pool, f.engine, key)["c"]
	if after.Place != before.Place || after.StepWait != record.StepWaitNone || after.JoinAttempt != before.JoinAttempt {
		t.Fatalf("the stale report moved C or started another join: %+v", after)
	}
	for _, previous := range []record.Run{critic, impl, test} {
		if again := taskRoleRun(t, f.pool, f.engine, key, "c", previous.Role); again.Ref != previous.Ref {
			t.Errorf("C's %s run changed from %v to %v", previous.Role, previous.Ref, again.Ref)
		}
		if starts := startsOfTask(t, f.pool, key, previous.Role, "c"); len(starts) != 0 {
			t.Errorf("the stale report queued C's %s: %+v", previous.Role, starts)
		}
	}
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		evidence, err := f.engine.store.Attestations(t.Context(), tx, key, 1)
		if err != nil {
			return err
		}
		if a, ok := evidenceOf(evidence, "a", "c", 1); ok {
			t.Errorf("C's early critic recorded an attestation of A: %+v", a)
		}
		if a, ok := evidenceOf(evidence, "a", "c", 3); ok {
			t.Errorf("C's stale tester reported evidence of A: %+v", a)
		}
		return nil
	})
}

func TestEngineStoredEarlyTesterGatesListedWork(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester", "implementer"}, agents: []claim.Agent{"test-c", "impl-c"},
			needs: []string{"a"}, attests: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"c"}, state: record.TaskWaiting})
	key := f.issue.Key
	proveTaskHead(t, f.pool, f.engine, key, "a")
	if a := tasksOf(t, f.pool, f.engine, key)["a"]; a.State != record.TaskPassed {
		t.Errorf("A became %s before its only tester reported, want passed", a.State)
	}
	deliverStart(t, f.pool, key, "c", claim.RoleTester)
	mustTake(t, "C's early tester passing A", f.complete("c", claim.RoleTester, "test-c", "pass", "early-pass"))
	if a := tasksOf(t, f.pool, f.engine, key)["a"]; a.State != record.TaskDone {
		t.Errorf("A was %s after its only tester passed, want done", a.State)
	}
	deliverStart(t, f.pool, key, "c", claim.RoleImplementer)
	mustTake(t, "C's implementation", f.complete("c", claim.RoleImplementer, "impl-c", "", "implementation"))
	assertTask(t, tasksOf(t, f.pool, f.engine, key), "c", record.TaskPassed, stepPlace(2))
}
