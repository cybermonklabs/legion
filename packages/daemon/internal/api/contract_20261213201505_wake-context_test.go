package api

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/pods"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: wakeContextContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/claims/context": reflect.TypeFor[ContextRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerWakeContext: {roots: typesOf(ContextResponse{}), bodies: []any{ContextResponse{Contexts: []WakeContext{
					{ID: "12", Content: "The idle release explanation, with the review entry.", WakeKind: pods.WakeRoleMessage, EventID: "original-event"},
					{ID: "20", Content: "The original message was unavailable.", WakeKind: pods.WakeFollowedTopic},
				}}}},
			}
		},
	})
}
