package workflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/checkstatetest"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// k1 and k2 read yes from the tester at serials 1 and 2. The event of serial 3 adds k3 to the
// head's set and says it fails, but one part of its payload does not read: its state, its reason,
// its head, its check, its repository or its set. It is no fact (intake.ErrUnreadableCheckState),
// so the live consumer applies nothing of it and serial 3 stays unheld. The tester's report naming
// serial 3 then waits for the fence rather than passing on k1 and k2 alone, and at the bound the
// architect is told once, naming the record and serial 3, with nothing moved. The same event as a
// release that reads it applies it, at its boot's catch-up under that boot's own id, fills the gap,
// and the move then sends the task back naming k3.
func TestAnUnreadableStatePayloadLeavesAGapTheTestingMoveWaitsOn(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	k3Fails := ofSet(stateOf("k3", "no", "fail"), "k1", "k2", "k3")
	k3Fails.Serial = 3
	for _, tc := range []struct {
		shape string
		field string
		value json.RawMessage
	}{
		{"a state that is no word", "state", json.RawMessage(`"Fails!"`)},
		{"a reason outside the list", "reason", json.RawMessage(`"not_placed"`)},
		{"a head that is no commit", "head", json.RawMessage(`"not-a-commit"`)},
		{"a check that is no string", "check", json.RawMessage(`3`)},
		{"an empty repo", "repo", json.RawMessage(`""`)},
		{"a set that is no list", "checks", json.RawMessage(`"k3"`)},
		{"a null set", "checks", json.RawMessage(`null`)},
	} {
		t.Run(tc.shape, func(t *testing.T) {
			r := newStatesRig(t, phase.Testing)
			r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"))
			seq := checkstatetest.Seq(3)
			whole := checkstatetest.Event(t, issue, statesRepo, headOne, seq, k3Fails)
			fact, _, err := intake.DecodeDispatchEvent("LEGION", issue, eventWithField(t, whole, tc.field, tc.value))
			if err == nil {
				r.apply("dispatch", checkstatetest.EventID(issue, seq), fact)
			}

			r.complete(headOne, 3)
			r.waitsFor(headOne, coreworkflow.WaitsForFence)
			if !errors.Is(err, intake.ErrUnreadableCheckState) || fact != nil {
				t.Fatalf("the event of serial 3 with %s decoded to %#v, %v; want intake.ErrUnreadableCheckState and no fact", tc.shape, fact, err)
			}
			r.fireWaitBound(r.engine, r.onlyBound())
			if told := r.fenceUnmetNotices(); len(told) != 1 || !strings.Contains(told[0].Reason, "test-1") || !strings.Contains(told[0].Reason, "serial 3") {
				t.Fatalf("at the bound the architect was told %+v, want one notice naming test-1 and serial 3", told)
			}
			assertPhase(t, r.pool, phase.Testing)

			read, _, err := intake.DecodeDispatchEvent("LEGION", issue, whole)
			if err != nil {
				t.Fatalf("decode the event of serial 3 whole: %v", err)
			}
			r.apply("daemon", fmt.Sprintf("check-states-catch-up:%s:%d:boot-2", issue, seq), read)
			r.movedBackFailing(headOne, failingOf("k3", "no", "fail"))
		})
	}
}
