package api

import (
	"reflect"
	"testing"
)

// The test rows of the agent-actions entry (contract_20261125182642_agent-actions.go): the five
// routes it adds that decode a body a plugin sends, and the fixtures of the two answers it adds.
// It adds no key to the state, so it has no state rows and no band to carry.
func init() {
	registerEntryTestRows(entryTestRows{
		entry: agentActionsContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/agents/stop":       reflect.TypeFor[ClaimRequest](),
			"POST /legion/v1/agents/retry":      reflect.TypeFor[ClaimRequest](),
			"POST /legion/v1/agents/suspend":    reflect.TypeFor[ClaimRequest](),
			"POST /legion/v1/agents/resume":     reflect.TypeFor[ClaimRequest](),
			"POST /legion/v1/issues/pod-update": reflect.TypeFor[PodUpdateRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				// One current body per claim state, with a held suspension and the retry's sentence.
				// Shaping restores only unknown at the removed source paths for older contracts.
				AnswerAgentAction: {roots: typesOf(AgentActionResponse{}), bodies: agentActionBodies()},
				// The pod update's golden own value (`issue-pod-update.json`): the three keys this
				// answer always writes, none of them omitempty.
				AnswerPodUpdate: {roots: typesOf(PodUpdateResponse{}), bodies: []any{PodUpdateResponse{
					Round:   "pod:9d3f0c7a-2b41-4a39-9f6b-6c1d0a7e5b22",
					Reasons: "the project's controller asked for the replacement of this pod",
					Opened:  true,
				}}},
			}
		},
	})
}

// agentActionBodies is one current AgentActionResponse per state, carrying every current key.
// The historical source rows stay in the contract metadata; no current fixture body names a
// source. Older readers receive only unknown through shapeAnswer.
func agentActionBodies() []any {
	bodies := make([]any, 0, len(agentActionStates))
	for _, state := range agentActionStates {
		bodies = append(bodies, AgentActionResponse{
			State:             state.Value,
			SuspensionHeld:    true,
			PhaseNotRestarted: "legion-legion-legion-209-tester stays failed, and the start of its phase testing waits for an admission slot of LEGION-209, which holds none; `read_state` (`legion claims list`) shows its state",
		})
	}
	return bodies
}
