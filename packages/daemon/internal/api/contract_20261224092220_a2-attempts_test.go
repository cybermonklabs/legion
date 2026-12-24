package api

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/engineevent"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: a2AttemptsContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/claims/wait": reflect.TypeFor[WaitRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerRuntimeHandle: {roots: typesOf(engineevent.EngineRuntimeHandle{}), bodies: []any{runtimeHandleGolden}},
			}
		},
	})
}

var runtimeHandleGolden = engineevent.EngineRuntimeHandle{
	RuntimeHandle: "rh-0b9c6a1e", IssueKey: "LEGION-208", RequestID: "0b9c6a1e-7c8f-4b2a-9d3e-1f2a3b4c5d6e",
	RunEpoch: 1, ModeEpoch: 2, TaskID: "t1", Role: "implementer", WorkLabel: "the change",
	Brief:    "Change the widget and open its pull request.",
	Checkout: engineevent.EngineCheckout{Repo: "acme/widgets", Ref: "legion-208-t1"},
	Inputs:   []engineevent.EngineWorkReport{},
}

// The answer this entry adds: runtime-handle.json is a requested implementer's work, with no
// pinned commit, no base and no earlier report.
func TestRuntimeHandleAnswerGolden(t *testing.T) {
	golden(t, "runtime-handle.json", runtimeHandleGolden)
}
