package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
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

func TestPeriodicAdmissionStillReportsCapabilitiesWithoutWakingTheController(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	registerController(t, pool)
	checks := 0
	admission.ReportCapabilities(func() []string {
		checks++
		return []string{"secrets", "resource-limits"}
	})
	tick(t, pool, admission, "tick-1")
	tick(t, pool, admission, "tick-2")
	if checks != 2 {
		t.Fatalf("two periodic passes checked capabilities %d times, want two", checks)
	}
	assertControllerNotices(t, pool, nil)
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
}
