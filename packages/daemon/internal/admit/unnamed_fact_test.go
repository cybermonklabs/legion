package admit

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type unnamedFact struct{ intake.DispatchIssue }

func TestAFactOfATypeTheWorkflowDoesNotNameLeavesOneErrorLine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logged bytes.Buffer
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelError})))
	seedWaiting(t, pool, "LEGION-208", "A")
	tick(t, pool, quiet(t, 0), "rank")
	deliver := func(source, id string, fact intake.Fact) {
		t.Helper()
		if _, err := applyRankedFact(t, t.Context(), pool, source, id, fact,
			Handlers(record.NewStore(), testProject, admission.engine, admission)...); err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
		if marked, err := intake.Applied(t.Context(), pool, source, []string{id}); err != nil || !marked[id] {
			t.Fatalf("%s is processed %v (%v), want it processed", id, marked[id], err)
		}
	}

	deliver("controller", "tick", intake.ControllerTick{})
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-208", Index: 0, AdmittedAt: fixedNow}})
	if logged.Len() != 0 {
		t.Fatalf("a fact of a type that admission takes logged %q, want no error line", logged.String())
	}

	deliver("dispatch", "unnamed", unnamedFact{intake.DispatchIssue{Key: "LEGION-209", Seq: 1}})
	if line := logged.String(); strings.Count(line, "\n") != 1 || !strings.Contains(line, "level=ERROR") ||
		!strings.Contains(line, "type=admit.unnamedFact") || !strings.Contains(line, "issue=LEGION-209") {
		t.Fatalf("the fact of an unnamed type logged %q, want one error line with its type and issue", line)
	}
}
