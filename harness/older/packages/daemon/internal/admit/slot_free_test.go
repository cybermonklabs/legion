package admit

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAReleasedSlotNoWaitingRootTakesWakesTheController(t *testing.T) {
	t.Parallel()
	slotFree := func(issue string) []effect {
		return []effect{{kind: record.OutboxKindControllerNotice, issue: issue, payload: record.ControllerNotice{Kind: record.SlotFreeNotice}}}
	}
	t.Run("a finished tree", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		registerController(t, pool)
		seedSlotted(t, pool, "LEGION-750", "A")

		apply(t, pool, admission, "phase-done", intake.DispatchIssue{Key: "LEGION-750", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "in_progress", Title: "active", Rank: "A", HandedOver: handed}, engineStub{store: record.NewStore(), done: "LEGION-750"})
		assertSlots(t, pool, nil)
		assertControllerNotices(t, pool, slotFree("LEGION-750"))
	})
	t.Run("verified native close releases without a controller wake", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
			return dispatch.WorkflowSnapshot{Issue: key, Project: testProject, Revision: 2, Status: "done"}, nil
		}, func(string) {})
		registerController(t, pool)
		seedSlotted(t, pool, "LEGION-750", "A")

		closed := intake.DispatchIssue{
			Key: "LEGION-750", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done",
			Title: "closed", Rank: "A", HandedOver: handed, VerifiedCloseAt: &fixedNow,
		}
		apply(t, pool, admission, "task-close", closed, engineStub{store: record.NewStore(), done: closed.Key})
		assertSlots(t, pool, nil)
		assertControllerNotices(t, pool, nil)
	})
	t.Run("two roots a human parked, in one fact", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 3, slog.New(slog.NewTextHandler(io.Discard, nil)))
		registerController(t, pool)
		seedSlotted(t, pool, "LEGION-FIRST", "A")
		seedSlotted(t, pool, "LEGION-SECOND", "B")
		seedSlotted(t, pool, "LEGION-KEPT", "C")
		second := issue(t, pool, "LEGION-SECOND")
		second.Status = "backlog"
		putIssue(t, pool, second)

		apply(t, pool, admission, "park-first", intake.DispatchIssue{Key: "LEGION-FIRST", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "backlog", Title: "LEGION-FIRST", Rank: "A", HandedOver: handed}, engineStub{})
		assertSlots(t, pool, []record.Slot{{Issue: "LEGION-KEPT", Index: 2, AdmittedAt: fixedNow}})
		assertControllerNotices(t, pool, slotFree("LEGION-FIRST"))
	})
	t.Run("a boot that finds a parked root", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		registerController(t, pool)
		seedSlotted(t, pool, "LEGION-750", "A")

		reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{{Key: "LEGION-750", ResolvedRepo: "acme/widgets", Title: "LEGION-750", Status: "icebox", Rank: "A", LastSeq: 2, HandedOver: true}}, 1, 1, true)
		assertSlots(t, pool, nil)
		assertControllerNotices(t, pool, slotFree("LEGION-750"))
	})
}

// If this test fails because it is brittle, delete it.
func TestAFreeSlotWakesTheControllerOnlyAtTheReleaseThatLeftItFree(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
	seedSlotted(t, pool, "LEGION-ACTIVE", "A")

	apply(t, pool, admission, "rename", intake.DispatchIssue{Key: "LEGION-ACTIVE", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "in_progress", Title: "renamed", Rank: "A", HandedOver: handed}, engineStub{})
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-ACTIVE", Index: 0, AdmittedAt: fixedNow}})
	assertControllerNotices(t, pool, nil)
}

func assertControllerNotices(t *testing.T, pool *pgxpool.Pool, want []effect) {
	t.Helper()
	var got []effect
	for _, row := range effects(t, pool) {
		if row.kind == record.OutboxKindControllerNotice {
			if notice, isNotice := row.payload.(record.ControllerNotice); isNotice {
				notice.Slots = nil
				row.payload = notice
			}
			got = append(got, row)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("controller notices = %#v, want %#v", got, want)
	}
}
