package core

import (
	"encoding/json"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func ReplayedBody(form apirefusal.Form, status int, stored []byte) []byte {
	if form != apirefusal.V2Problem || status/100 == 2 {
		return stored
	}
	return keptProblem(status, stored)
}

func keptProblem(status int, stored []byte) []byte {
	var parsed apirefusal.ErrorBody
	if json.Unmarshal(stored, &parsed) != nil || parsed.Code == "" {
		return stored
	}
	code, _ := apicode.ByName(parsed.Code)
	problem, err := apirefusal.ProblemOf(parsed.Code, apirefusal.Title(code, status), status, withProblemInvocationSteps(stored))
	if err != nil {
		return stored
	}
	return problem
}

func withProblemInvocationSteps(stored []byte) []byte {
	members, err := apirefusal.ObjectMembers(stored)
	if err != nil {
		return stored
	}
	plain, problem := apirefusal.InvocationStepsMember(apirefusal.V2), apirefusal.InvocationStepsMember(apirefusal.V2Problem)
	held := slices.ContainsFunc(members, func(member apirefusal.Member) bool { return member.Name == problem })
	restated := make([]apirefusal.Member, 0, len(members))
	for _, member := range members {
		if member.Name == plain {
			if held {
				continue
			}
			member.Name, held = problem, true
		}
		restated = append(restated, member)
	}
	return apirefusal.JoinMembers(restated)
}
