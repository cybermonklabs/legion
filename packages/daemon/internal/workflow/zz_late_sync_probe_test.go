package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Scratch probe, never committed: the fix's completion and the tester's report arrive before the
// fix's own synchronize.
func TestScratchLateSynchronizeOfAFixBesideAWithdrawnAsk(t *testing.T) {
	r := askedOfImplementer(t, returnEngine())
	move(t, r.pool, r.engine, "LEGION-208", TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	r.fails(fixHead, "k-ci")
	r.readJob(intake.FixJobRead{Name: "unit", URL: fixPage})
	queued := len(mergeForwardMessages(t, r.pool))
	if result := r.apply("fix-done-first", fixCompletion(headTwo)); result.Refusal != nil {
		t.Fatalf("the fix's completion before its synchronize was refused: %+v", result.Refusal)
	}
	r.at(fixHead, stateOf("k-unit", stateYes, "", "tester"), ciPassing("k-ci2"))
	if result := r.testerCompletesAt(fixHead, "test-at-x"); result.Refusal != nil {
		t.Fatalf("the tester's report at X before the fix's synchronize was refused: %+v", result.Refusal)
	}
	t.Logf("fix after the way: %+v", r.latestFix())
	r.fixPushes(headTwo)
	t.Logf("ask after the late synchronize: %+v", r.asked())
	t.Logf("merge-forward messages before %d, after %d: %+v", queued, len(mergeForwardMessages(t, r.pool)), mergeForwardMessages(t, r.pool))
	starts := r.startsOf(claim.RoleTester)
	t.Logf("tester starts: %+v", starts)
	if asked := r.asked(); asked != nil && asked.Landed != "" {
		t.Errorf("the late synchronize of the fix's own push recorded an ordinary landing of the withdrawn ask: %+v", asked)
	}
}
