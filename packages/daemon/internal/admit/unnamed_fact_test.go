package admit

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type unnamedFact struct{ intake.DispatchIssue }

func TestAFactOfATypeTheWorkflowDoesNotNameFailsAndIsLeftForItsNextDelivery(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedWaiting(t, pool, "LEGION-208", "A")
	tick(t, pool, quiet(t, 0), "rank")
	deliver := func(source, id string, fact intake.Fact) (processed bool, err error) {
		t.Helper()
		result, err := applyRankedFact(t, t.Context(), pool, source, id, fact,
			Handlers(record.NewStore(), testProject, admission.engine, admission)...)
		if result.Refusal != nil || result.Unspent || result.Duplicate {
			t.Fatalf("%s = %+v, want no refusal, nothing unspent and no duplicate", id, result)
		}
		marked, readErr := intake.Applied(t.Context(), pool, source, []string{id})
		if readErr != nil {
			t.Fatalf("read whether %s is processed: %v", id, readErr)
		}
		return marked[id], err
	}

	if processed, err := deliver("controller", "tick", intake.ControllerTick{}); err != nil || !processed {
		t.Fatalf("the admission tick = processed %v, %v, want it processed", processed, err)
	}
	admitted := []record.Slot{{Issue: "LEGION-208", Index: 0, AdmittedAt: fixedNow}}
	assertSlots(t, pool, admitted)

	moved := intake.DispatchIssue{Key: "LEGION-209", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "todo",
		Title: "Queued", Rank: "B", HandedOver: handed}
	before := effects(t, pool)
	processed, err := deliver("dispatch", "unnamed", unnamedFact{moved})
	if err == nil || !strings.Contains(err.Error(), "the workflow does not name the fact type admit.unnamedFact") || processed {
		t.Fatalf("the fact of an unnamed type = processed %v, %v, want the workflow's own error and the event left for its next delivery", processed, err)
	}
	if recorded, after := maybeIssue(t, pool, "LEGION-209"), effects(t, pool); recorded != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("the failed fact recorded %+v and left the outbox %+v, want no record and %+v", recorded, after, before)
	}

	if processed, err := deliver("dispatch", "moved", moved); err != nil || !processed {
		t.Fatalf("the event after it = processed %v, %v, want it processed", processed, err)
	}
	if queued := issue(t, pool, "LEGION-209"); queued.Phase != phase.Admitted {
		t.Fatalf("LEGION-209 stands in %s, want admitted", queued.Phase)
	}
	assertSlots(t, pool, admitted)
	assertWaiting(t, pool, []string{"LEGION-209"})
}
