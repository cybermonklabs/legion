package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A root its architect closes before its first phase frees its admission slot in the same fact,
// and the next waiting root takes it: no human status write is needed to end the tree.
func TestAClosedRootFreesItsSlotForTheNextWaitingRoot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	seedSlotted(t, pool, "LEGION-750", "A")
	seedWaiting(t, pool, "LEGION-NEXT", "B")

	result, err := applyRankedFact(t, context.Background(), pool, "api", "close", intake.CloseRoot{Issue: "LEGION-750", Reason: "no change"}, admission.engine, admission)
	if err != nil || result.Refusal != nil {
		t.Fatalf("close = %+v, %v", result.Refusal, err)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-NEXT", Index: 0, AdmittedAt: fixedNow}})
	assertWaiting(t, pool, nil)
}
