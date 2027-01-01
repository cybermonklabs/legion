package admit

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type unnamedFact struct{ intake.DispatchIssue }

//nolint:paralleltest // slog.SetDefault changes the whole process's logger, which ApplyFact writes to.
func TestAFactOfATypeTheWorkflowDoesNotNameLeavesOneErrorLine(t *testing.T) {
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	pool := migratedPool(t)
	admission := quiet(t, 1)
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

	unnamed := unnamedFact{intake.DispatchIssue{Key: "LEGION-209"}}
	for _, id := range []string{"dispatch-7", "dispatch-8", "dispatch-7"} {
		deliver("dispatch", id, unnamed)
	}
	lines := strings.Split(strings.TrimSuffix(logged.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("two events of an unnamed type, the first delivered again, logged %q, want one line for each event", lines)
	}
	for i, id := range []string{"dispatch-7", "dispatch-8"} {
		for _, want := range []string{"level=ERROR", "type=admit.unnamedFact", "issue=LEGION-209", "source=dispatch", "event_id=" + id} {
			if !strings.Contains(lines[i], want) {
				t.Errorf("the line of %s is %q, want it to hold %s", id, lines[i], want)
			}
		}
	}
}
