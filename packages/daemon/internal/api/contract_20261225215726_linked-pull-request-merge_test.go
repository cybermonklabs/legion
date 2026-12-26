package api

import (
	"reflect"
	"testing"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: linkedPullRequestMergeContract,
		requests: map[string]reflect.Type{
			"POST " + linkedDependencyMergePath: reflect.TypeFor[LinkedMergeRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerLinkedMerge: {roots: typesOf(LinkedMergeResponse{}), bodies: []any{
					LinkedMergeResponse{Head: linkedMergeHead, QueueEntry: "queue-entry-5792", QueueEvidence: linkedQueueObservedFinalRead, DependencyRecorded: true},
					LinkedMergeResponse{Head: linkedMergeHead, QueueEntry: "queue-entry-5792", QueueEvidence: linkedQueueEnqueueConfirmed, DependencyRecorded: true},
				}},
			}
		},
	})
}
