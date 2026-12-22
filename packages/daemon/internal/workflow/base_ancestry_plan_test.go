package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestChangingAStoppedTasksBaseClearsItsAncestryAndRejectsAnOldRead(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"reviewer:a"}, agents: []claim.Agent{"rev-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"tester:b"}, agents: []claim.Agent{"test-b"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a", "b"}, state: record.TaskStopped, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"tester:d"}, agents: []claim.Agent{"test-d"}, needs: []string{"c"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "c", "legion/LEGION-208.c")
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		if err := records.SetPassedHead(ctx, tx, root.Key, root.Generation, "c", "head-c"); err != nil {
			return err
		}
		for _, pair := range [][2]string{{"a", "head-a"}, {"c", "head-c"}} {
			wrote, err := recordHeldOnBase(ctx, tx, records, root.Key, root.Generation, pair[0], pair[1])
			if err != nil {
				return err
			}
			if !wrote {
				t.Fatalf("seed base ancestry for %s wrote nothing", pair[0])
			}
		}
		return nil
	})
	oldBase := "legion/LEGION-208.c.join"
	// The later version keeps d, c's tester: main's plan rule refuses a plan where a task's work no
	// step attests (record.HoldPlanSinks' sibling check).
	result := applyFactsRaw(t, pool, engine)("new-base", laterVersion(t, root.Key, root.Generation, 2,
		keyed(t, "a", "", []string{"reviewer:a"}),
		keyed(t, "b", "", []string{"tester:b"}),
		keyed(t, "c", "", []string{"implementer:c"}, "a", "b"),
		keyed(t, "d", "", []string{"tester:d"}, "c")))
	mustTake(t, "the version changing c's base", result)
	tasks := tasksOf(t, pool, engine, root.Key)
	if c := tasks["c"]; c.PassedHead != "head-c" || c.PassedHeadOnBase != "" {
		t.Fatalf("c after the base changed = %+v, want its passed head but no ancestry answer", c)
	}
	if a := tasks["a"]; a.PassedHeadOnBase != "head-a" {
		t.Fatalf("unchanged base lost a's ancestry: %+v", a)
	}
	if got := issueOutboxOf(t, pool, root.Key, "base_ancestry_read"); len(got) != 1 {
		t.Fatalf("the changed base queued %d reads, want one", len(got))
	}
	mustTake(t, "the late old-base result", applyFactsRaw(t, pool, engine)("old-base-result", intake.PassedHeadOnBase{
		Issue: root.Key, Generation: root.Generation, Task: "c", Head: "head-c", Repo: root.Repo, Base: oldBase, Tip: "tip-of-" + oldBase, Held: true}))
	if c := tasksOf(t, pool, engine, root.Key)["c"]; c.PassedHeadOnBase != "" {
		t.Fatalf("an old-base result restored c's ancestry: %+v", c)
	}
}

func TestRepositoryCorrectionClearsAncestryAndRejectsAnOldRead(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	seedTasks(t, pool, root.Key, root.Generation, planTask{id: "m", steps: []string{"implementer", "tester"},
		agents: []claim.Agent{"impl-m", "test-m"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.SetPassedHead(t.Context(), tx, root.Key, root.Generation, "m", "head-m"); err != nil {
			return err
		}
		wrote, err := recordHeldOnBase(t.Context(), tx, records, root.Key, root.Generation, "m", "head-m")
		if err == nil && !wrote {
			t.Fatal("seed ancestry wrote nothing")
		}
		return err
	})
	fact := readAt(intake.DispatchIssue{Key: root.Key, PreparedAgainst: root.Repo, ResolvedRepo: "acme/widgets"}, "acme/widgets", "main")
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.ApplyRepositoryChange(ctx, tx, root, fact)
	})
	if m := tasksOf(t, pool, engine, root.Key)["m"]; m.PassedHead != "head-m" || m.PassedHeadOnBase != "" {
		t.Fatalf("m after repository correction = %+v, want the passed head and no old ancestry", m)
	}
	if got := issueOutboxOf(t, pool, root.Key, "base_ancestry_read"); len(got) != 1 {
		t.Fatalf("repository correction queued %d ancestry reads, want one", len(got))
	}
	mustTake(t, "the late old-repository result", applyFactsRaw(t, pool, engine)("old-repository-result", intake.PassedHeadOnBase{
		Issue: root.Key, Generation: root.Generation, Task: "m", Head: "head-m", Repo: root.Repo, Base: root.DefaultBranch,
		Tip: "tip-of-" + root.DefaultBranch, Held: true}))
	if m := tasksOf(t, pool, engine, root.Key)["m"]; m.PassedHeadOnBase != "" {
		t.Fatalf("an old-repository result restored m's ancestry: %+v", m)
	}
}
