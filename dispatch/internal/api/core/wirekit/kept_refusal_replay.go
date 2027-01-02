package wirekit

import (
	"encoding/json"
	"slices"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/apirefusal"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/refusalform"
)

func ReplayedBody(form refusalform.Form, status int, stored []byte) []byte {
	if form != refusalform.V2Problem || status/100 == 2 {
		return stored
	}
	return keptProblem(status, stored)
}

func keptProblem(status int, stored []byte) []byte {
	var parsed refusalform.ErrorBody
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
