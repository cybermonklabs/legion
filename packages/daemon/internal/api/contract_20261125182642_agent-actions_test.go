package api

import (
	"reflect"
	"testing"
)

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
				AnswerAgentAction: {roots: typesOf(AgentActionResponse{}), bodies: agentActionBodies()},
				AnswerPodUpdate: {roots: typesOf(PodUpdateResponse{}), bodies: []any{PodUpdateResponse{
					Round:   "pod:9d3f0c7a-2b41-4a39-9f6b-6c1d0a7e5b22",
					Reasons: "the project's controller asked for the replacement of this pod",
					Opened:  true,
				}}},
			}
		},
	})
}

func agentActionBodies() []any {
	bodies := make([]any, 0, len(agentActionStates))
	for i, state := range agentActionStates {
		bodies = append(bodies, AgentActionResponse{
			State:             state.Value,
			Claim:             "legion-legion-legion-209-tester",
			SuspendedBy:       suspendSources[i%len(suspendSources)].Value,
			SuspensionHeld:    true,
			SuspensionHeldBy:  suspendSources[(i+1)%len(suspendSources)].Value,
			PhaseNotRestarted: "legion-legion-legion-209-tester stays failed, and the start of its phase testing waits for an admission slot of LEGION-209, which holds none; `read_state` (`legion claims list`) shows its state",
		})
	}
	return bodies
}
