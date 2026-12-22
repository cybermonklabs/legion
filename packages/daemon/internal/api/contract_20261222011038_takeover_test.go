package api

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const takeoverFixtureMessage = "When the takeover settles, your architect claim ends and its session is forgotten."

func init() {
	registerEntryTestRows(entryTestRows{
		entry: takeoverContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/children/acknowledge-takeover": reflect.TypeFor[AcknowledgeTakeoverRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerTakeIn: {bodies: []any{
					TakeInResponse{Operation: takeInFixtureOperation, State: record.TakeInPending, Kind: record.TakeInKindTakeIn},
					TakeInResponse{Operation: takeInFixtureOperation, State: record.TakeInTaken, Kind: record.TakeInKindTakeover},
				}},
				AnswerAcknowledgeTakeover: {roots: typesOf(AcknowledgeTakeoverResponse{}), bodies: []any{
					AcknowledgeTakeoverResponse{Operation: takeInFixtureOperation, State: record.TakeInAcknowledged, Message: takeoverFixtureMessage},
					AcknowledgeTakeoverResponse{Operation: takeInFixtureOperation, State: record.TakeInPending},
					AcknowledgeTakeoverResponse{Operation: takeInFixtureOperation, State: record.TakeInTaken},
					AcknowledgeTakeoverResponse{Operation: takeInFixtureOperation, State: record.TakeInRefused},
				}},
			}
		},
	})
}

func TestTakeoverAnswerGolden(t *testing.T) {
	take := TakeInResponse{
		Operation: takeInFixtureOperation,
		State:     record.TakeInTaken,
		Kind:      record.TakeInKindTakeover,
	}
	before := entryNumber(takeoverContract) - 1
	legacy, _ := shapeAnswer(AnswerTakeIn, take, before, before)
	want := take
	want.Kind = ""
	if legacy != want {
		t.Fatalf("take-in answer before the takeover entry = %+v, want %+v", legacy, want)
	}
	current := entryNumber(takeoverContract)
	answer, _ := shapeAnswer(AnswerTakeIn, take, current, current)
	golden(t, "takeover.json", answer)
}

func TestAcknowledgeTakeoverAnswerGolden(t *testing.T) {
	golden(t, "acknowledge-takeover.json", AcknowledgeTakeoverResponse{
		Operation: takeInFixtureOperation,
		State:     record.TakeInAcknowledged,
		Message:   takeoverFixtureMessage,
	})
}
