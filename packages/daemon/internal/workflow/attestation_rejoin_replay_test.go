package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestEngineListedInputRejoinsOnlyTheTesterAfterImplementation(t *testing.T) {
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
	assertWaits(t, tasksOf(t, f.pool, f.engine, key), "c", stepPlace(3), record.StepWaitJoin)
	joinEnds(t, f.pool, f.engine, key, "c")
	for _, role := range []claim.Role{"critic", claim.RoleImplementer} {
		if starts := startsOfTask(t, f.pool, key, role, "c"); len(starts) != 0 {
			t.Fatalf("C's rejoin queued its already completed %s: %+v", role, starts)
		}
	}
	assertWaits(t, tasksOf(t, f.pool, f.engine, key), "c", stepPlace(3), record.StepWaitNone)
	if again := taskRoleRun(t, f.pool, f.engine, key, "c", "critic"); again.Ref != critic.Ref {
		t.Errorf("C's critic run changed from %v to %v", critic.Ref, again.Ref)
	}
	if again := taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleImplementer); again.Ref != impl.Ref {
		t.Errorf("C's implementation run changed from %v to %v", impl.Ref, again.Ref)
	}
	deliverStart(t, f.pool, key, "c", claim.RoleTester)
	if again := taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleTester); again.Entry.Entry <= test.Entry.Entry {
		t.Errorf("C's tester did not start on a new entry: first %d, new %d", test.Entry.Entry, again.Entry.Entry)
	}
	mustTake(t, "C's test of the corrected input", f.complete("c", claim.RoleTester, "test-c", "pass", "test-rejoined"))
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		evidence, err := f.engine.store.Attestations(t.Context(), tx, key, 1)
		if err != nil {
			return err
		}
		if a, ok := evidenceOf(evidence, "a", "c", 1); ok {
			t.Errorf("C's early critic recorded an attestation of A: %+v", a)
		}
		if a, ok := evidenceOf(evidence, "a", "c", 3); !ok || a.SourceHead != "head-a2" || a.Verdict != "pass" {
			t.Errorf("C's tester has evidence %+v, want a pass of A at head-a2", a)
		}
		return nil
	})
}

func TestEngineStoredEarlyTesterGatesListedWorkWithoutReplayingImplementation(t *testing.T) {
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
	implementation := taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleImplementer)

	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), f.engine.store
		if err := store.MoveTask(ctx, tx, storedTaskID(t, tx, store, key, 1, "a"), stepPlace(1), record.TaskPassed); err != nil {
			return err
		}
		if err := store.SetPassedHead(ctx, tx, key, 1, "a", "head-a2"); err != nil {
			return err
		}
		return store.SetJoinedHeads(ctx, tx, key, 1, "a", "head-a2", nil)
	})
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, key, "settle:"+key)
	})
	assertWaits(t, tasksOf(t, f.pool, f.engine, key), "c", stepPlace(1), record.StepWaitJoin)
	joinEnds(t, f.pool, f.engine, key, "c")
	deliverStart(t, f.pool, key, "c", claim.RoleTester)
	mustTake(t, "C's tester passing A again", f.complete("c", claim.RoleTester, "test-c", "pass", "early-pass-again"))
	assertTask(t, tasksOf(t, f.pool, f.engine, key), "c", record.TaskPassed, stepPlace(2))
	if again := taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleImplementer); again.Ref != implementation.Ref {
		t.Errorf("C's implementation run changed from %v to %v", implementation.Ref, again.Ref)
	}
	if starts := startsOfTask(t, f.pool, key, claim.RoleImplementer, "c"); len(starts) != 0 {
		t.Errorf("C's early tester restarted completed implementation: %+v", starts)
	}
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		evidence, err := f.engine.store.Attestations(t.Context(), tx, key, 1)
		if err != nil {
			return err
		}
		if a, ok := evidenceOf(evidence, "a", "c", 1); !ok || a.SourceHead != "head-a2" || a.Verdict != "pass" {
			t.Errorf("C's early tester has evidence %+v, want a pass of A at head-a2", a)
		}
		return nil
	})
}

type replaySettleLoader struct {
	CoreEvents
	load func(context.Context, pgx.Tx, string, string) error
}

func (d replaySettleLoader) Settle(ctx context.Context, tx pgx.Tx, issue, key string) error {
	return d.load(ctx, tx, issue, key)
}

func TestEngineLoadsReplayMarkedWaiterForSettle(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester", "implementer"}, agents: []claim.Agent{"test-c", "impl-c"},
			needs: []string{"a"}, attests: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"c"}, state: record.TaskWaiting})
	key := f.issue.Key
	proveTaskHead(t, f.pool, f.engine, key, "a")
	deliverStart(t, f.pool, key, "c", claim.RoleTester)
	mustTake(t, "C's early test", f.complete("c", claim.RoleTester, "test-c", "pass", "early-pass"))
	deliverStart(t, f.pool, key, "c", claim.RoleImplementer)
	mustTake(t, "C's implementation", f.complete("c", claim.RoleImplementer, "impl-c", "", "implementation"))
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), f.engine.store
		if err := store.MoveTask(ctx, tx, storedTaskID(t, tx, store, key, 1, "a"), stepPlace(1), record.TaskPassed); err != nil {
			return err
		}
		if err := store.SetPassedHead(ctx, tx, key, 1, "a", "head-a2"); err != nil {
			return err
		}
		return store.SetJoinedHeads(ctx, tx, key, 1, "a", "head-a2", nil)
	})
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, key, "settle:"+key)
	})
	assertWaits(t, tasksOf(t, f.pool, f.engine, key), "c", stepPlace(1), record.StepWaitJoin)
	joinEnds(t, f.pool, f.engine, key, "c")
	deliverStart(t, f.pool, key, "c", claim.RoleTester)
	called := false
	original := f.engine.coreEvents
	f.engine.coreEvents = replaySettleLoader{CoreEvents: original, load: func(ctx context.Context, tx pgx.Tx, issue, event string) error {
		if event != "attestation-replay:c" {
			return original.Settle(ctx, tx, issue, event)
		}
		s, err := loadCoreState(ctx, tx, f.engine, issue)
		if err != nil {
			return err
		}
		for _, task := range s.Tasks {
			if task.ID != "c" {
				continue
			}
			called = true
			if task.At != 1 || task.Wait != coreworkflow.WaitAttestation {
				t.Errorf("loader did not retain replay wait: at %d, wait %q", task.At, task.Wait)
			}
			for _, input := range task.JoinedInputs {
				if input.Key == coreworkflow.AttestationReplayKey("c") && input.Head == "2" {
					return nil
				}
			}
			t.Errorf("loader omitted replay marker: %+v", task.JoinedInputs)
			break
		}
		return nil
	}}
	onTask(t, f.pool, f.engine, key, "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		forward := Row{FromPlace: stepPlace(1), ToPlace: stepPlace(2)}
		done, err := f.engine.settleAttestationReplay(ctx, tx, s, forward, false)
		if err == nil && !done {
			t.Error("the forward replay row did not request settle")
		}
		return err
	})
	if !called {
		t.Fatal("loader did not see C in the replay settle")
	}
}
