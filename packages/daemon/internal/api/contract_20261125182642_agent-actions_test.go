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
				// The agent actions' answer, one body per state a claim can stand in after one, each
				// naming a suspension landed and one held, so every value the table declares at the
				// answer's three enumerated fields is carried by some body (agentActionBodies). The
				// goldens (`agent-*.json`) pin real answers, which name a suspender only where one
				// holds; a fixture body is maximal.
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

// agentActionBodies is one AgentActionResponse per state the daemon still serves in the agent
// actions' `state`: each value of agentActionStates that has not left the field (the
// claim-suspension-removed entry takes `suspended` out). Each carries the retry's
// `phaseNotRestarted` too, which the claim start entry added (claimStartContract), so the records
// from that entry on describe it and shapeAnswer takes it off every record below. No body carries
// `suspendedBy`, `suspensionHeld` or `suspensionHeldBy`, which the claim-suspension-removed entry
// took off the answer (optionalKeysNoLongerWritten).
func agentActionBodies() []any {
	left := map[string]bool{}
	for _, field := range EnumeratedFields() {
		if field.Answer != AnswerAgentAction || field.KeyPath != "state" {
			continue
		}
		for _, value := range field.Values {
			left[value.Value] = value.LeftAt != 0
		}
	}
	bodies := make([]any, 0, len(agentActionStates))
	for _, state := range agentActionStates {
		if left[state.Value] {
			continue
		}
		bodies = append(bodies, AgentActionResponse{
			State:             state.Value,
			PhaseNotRestarted: "legion-legion-legion-209-tester stays failed, and the start of its phase testing waits for an admission slot of LEGION-209, which holds none; `read_state` (`legion claims list`) shows its state",
		})
	}
	return bodies
}
