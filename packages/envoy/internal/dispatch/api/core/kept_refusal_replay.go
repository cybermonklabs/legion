package core

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
)

func replayedAnswer(form refusalform.Form, status int, stored []byte, kept *apirefusal.ProblemRepresentation) (body []byte, problem bool, err error) {
	if kept != nil {
		restored, err := kept.Restore(status, stored)
		if err != nil {
			return nil, false, fmt.Errorf("restore a kept problem: %w", err)
		}
		return restored, true, nil
	}
	if status/100 == 2 || form != refusalform.V2Problem {
		return stored, false, nil
	}
	var parsed refusalform.ErrorBody
	if json.Unmarshal(stored, &parsed) != nil || parsed.Code == "" {
		return stored, false, nil
	}
	code, _ := apicode.ByName(parsed.Code)
	restated, err := apirefusal.ProblemOf(parsed.Code, apirefusal.Title(code, status), status, withProblemInvocationSteps(stored))
	if err != nil {
		return stored, false, nil
	}
	return restated, true, nil
}

func withProblemInvocationSteps(stored []byte) []byte {
	members, err := apirefusal.ObjectMembers(stored)
	if err != nil {
		return stored
	}
	plain, problem := refusalform.InvocationStepsMember(refusalform.V2), refusalform.InvocationStepsMember(refusalform.V2Problem)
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
