package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func registerController(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	token, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	generation, err := st.MintController(ctx, token, []byte("capability"))
	if err != nil {
		t.Fatalf("mint the controller capability: %v", err)
	}
	if ok, err := st.RegisterController(ctx, token, generation, "ses-controller", []byte("secret"), time.Now(), 0); err != nil || !ok {
		t.Fatalf("register the controller = %t, %v", ok, err)
	}
}

func tick(t *testing.T, pool *pgxpool.Pool, admission *Admission, eventID string) {
	t.Helper()
	if _, err := applyRankedFact(t, context.Background(), pool, "controller", eventID, intake.ControllerTick{}, engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact %s: %v", eventID, err)
	}
}

func unlabelledTodo(key string) intake.DispatchIssue {
	return intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "todo", Title: key, Rank: "M"}
}

<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
func TestTheControllerTickWakesNoControllerWhateverTheSlots(t *testing.T) {
	t.Parallel()
=======
func TestAnUnlabelledTodoLeavesCapacityAvailableWithoutWakingTheController(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	registerController(t, pool)
	seedSlotted(t, pool, "LEGION-RUNNING", "A")
	apply(t, pool, admission, "todo-1", unlabelledTodo("LEGION-1"), engineStub{})
	apply(t, pool, admission, "todo-2", unlabelledTodo("LEGION-2"), engineStub{})
	for _, key := range []string{"LEGION-1", "LEGION-2"} {
		if got := maybeIssue(t, pool, key); got != nil {
			t.Fatalf("unlabelled todo issue %s was recorded: %#v", key, got)
		}
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-RUNNING", Index: 0, AdmittedAt: fixedNow}})
	assertControllerNotices(t, pool, nil)
}

// The tick wakes no controller: the controller gets only the creation, close and priority-change feeds
// (dispatch://INFRA-3570/spec#b-w-engine-controller-feeds).
func TestTheControllerTickWakesNoControllerWhateverTheSlots(t *testing.T) {
	t.Parallel()
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
	t.Run("no controller registered", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		tick(t, pool, admission, "tick-1")
		assertControllerNotices(t, pool, nil)
	})
	t.Run("a free slot and repeated ticks", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		registerController(t, pool)
		tick(t, pool, admission, "tick-1")
		tick(t, pool, admission, "tick-2")
		assertControllerNotices(t, pool, nil)
	})
	t.Run("the only slot held by a tree whose root has not started", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		registerController(t, pool)
		seedSlotted(t, pool, "LEGION-WAITING-ON-CLAIM", "A")
		for i := range 24 {
			tick(t, pool, admission, fmt.Sprintf("tick-%d", i))
		}
		assertControllerNotices(t, pool, nil)
	})
	t.Run("the only slot held by a started tree", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		registerController(t, pool)
		seedSlotted(t, pool, "LEGION-RUNNING", "A")
		running := issue(t, pool, "LEGION-RUNNING")
		running.Phase = phase.Planning
		putIssue(t, pool, running)
		tick(t, pool, admission, "tick-1")
		assertControllerNotices(t, pool, nil)
	})
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
=======
}

func TestNoControllerWakeCarriesWhatLegionWaitsOn(t *testing.T) {
	t.Parallel()
	t.Run("the tick and an unlabelled todo queue nothing", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		registerController(t, pool)
		seedSlotted(t, pool, "LEGION-208", "A")
		seedWaiting(t, pool, "LEGION-211", "B")
		putIssue(t, pool, record.Issue{
			Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: testProject, Title: "LEGION-209", Tree: "LEGION-208", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "C",
		})
		seedMirror(t, pool, "LEGION-209", "todo", "LEGION-300")
		seedMirror(t, pool, "LEGION-211", "todo", "LEGION-301")
		seedMirror(t, pool, "LEGION-300", "in_progress")

		apply(t, pool, admission, "todo-1", unlabelledTodo("LEGION-1"), engineStub{})
		tick(t, pool, admission, "tick-1")

		assertControllerNotices(t, pool, nil)
	})
	t.Run("a freed slot queues nothing", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		registerController(t, pool)
		seedSlotted(t, pool, "LEGION-208", "A")
		seedWaiting(t, pool, "LEGION-211", "B")
		seedMirror(t, pool, "LEGION-211", "todo", "LEGION-301")

		apply(t, pool, admission, "phase-done", intake.DispatchIssue{Key: "LEGION-208", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "in_progress", Title: "LEGION-208", Rank: "A", HandedOver: handed}, engineStub{store: record.NewStore(), done: "LEGION-208"})

		assertControllerNotices(t, pool, nil)
	})
}

func TestMultipleSlotReleasesDoNotWakeTheController(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 3)
	registerController(t, pool)
	seedSlotted(t, pool, "LEGION-208", "A")
	seedSlotted(t, pool, "LEGION-212", "B")

	apply(t, pool, admission, "first-done", intake.DispatchIssue{Key: "LEGION-208", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "in_progress", Title: "LEGION-208", Rank: "A", HandedOver: handed}, engineStub{store: record.NewStore(), done: "LEGION-208"})
	apply(t, pool, admission, "second-done", intake.DispatchIssue{Key: "LEGION-212", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "in_progress", Title: "LEGION-212", Rank: "B", HandedOver: handed}, engineStub{store: record.NewStore(), done: "LEGION-212"})

	assertSlots(t, pool, nil)
	assertControllerNotices(t, pool, nil)
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
}
