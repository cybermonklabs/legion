package api

import (
	"reflect"
	"testing"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: turnAskContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/claims/turn-ask": reflect.TypeFor[TurnAskRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerTurnAsk: {roots: typesOf(TurnAskResponse{}), bodies: []any{turnAskGolden}},
			}
		},
	})
}

var turnAskGolden = TurnAskResponse{Start: true}

func TestTurnAskAnswerGolden(t *testing.T) {
	t.Parallel()
	golden(t, "turn-ask.json", turnAskGolden)
}
