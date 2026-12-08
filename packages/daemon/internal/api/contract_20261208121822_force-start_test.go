package api

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:    forceStartContract,
		requests: map[string]reflect.Type{"POST /legion/v1/issues/{key}/force-start": reflect.TypeFor[ForceStartRequest]()},
		answers: func(t *testing.T) map[AnswerID]answerFixture {
			t.Helper()
			return map[AnswerID]answerFixture{AnswerForceStart: {
				roots: typesOf(dispatch.ForceStartResult{}),
				bodies: []any{
					dispatch.ForceStartResult{RequestID: "b812db76-195c-432d-a076-389a9ce25b14", Issue: "LEGION-208", State: "started", Generation: new(uint64(1))},
					dispatch.ForceStartResult{RequestID: "c812db76-195c-432d-a076-389a9ce25b14", Issue: "LEGION-209", State: "refused", Generation: new(uint64(1)), Code: "FORCE_START_DESIGN_GATE", Message: "the design gate is closed"},
				},
			}}
		},
	})
}

func TestForceStartAnswerGolden(t *testing.T) {
	golden(t, "force-start.json", dispatch.ForceStartResult{RequestID: "b812db76-195c-432d-a076-389a9ce25b14", Issue: "LEGION-208", State: "started", Generation: new(uint64(1))})
}
