package admit

import (
	"io"
	"log/slog"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A ready issue and a released slot still give the controller work. Neither path
// writes the retired unslotted or awaiting-person notices.
func TestNoNoticeGivesNoAct(t *testing.T) {
	t.Parallel()
	t.Run("todo", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		registerController(t, pool)
		apply(t, pool, admission, "todo", unlabelledTodo("LEGION-1"), engineStub{})
		assertControllerNotices(t, pool, []effect{{kind: record.OutboxKindControllerNotice, issue: "LEGION-1", payload: record.ControllerNotice{Kind: record.TodoNotice}}})
	})
	t.Run("slot free", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		registerController(t, pool)
		seedSlotted(t, pool, "LEGION-750", "A")
		apply(t, pool, admission, "phase-done", intake.DispatchIssue{Key: "LEGION-750", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "in_progress", Title: "active", Rank: "A", HandedOver: handed}, engineStub{store: record.NewStore(), done: "LEGION-750"})
		assertControllerNotices(t, pool, []effect{{kind: record.OutboxKindControllerNotice, issue: "LEGION-750", payload: record.ControllerNotice{Kind: record.SlotFreeNotice}}})
	})
}
