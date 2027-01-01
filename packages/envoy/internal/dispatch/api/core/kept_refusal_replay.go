package core

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/refusalform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

// projectKeptRefusal leaves a kept refusal its status and its code alone for a caller who doesn't see every project.
// Its words can name a hidden item, and they can quote what the request sent: a rule that looked for hidden names in
// them would tell the sender which of the names exist. A 404 keeps its words, since every caller gets those for a row
// that isn't there. The routes that change an issue have a rule of their own (ProjectKeptIssueKeys).
func (s *Server) projectKeptRefusal(ctx context.Context, status int, body []byte) ([]byte, error) {
	route, mounted := MountedRoute(ctx)
	if !mounted || status < http.StatusBadRequest || status == http.StatusNotFound ||
		route.Sight != routing.SightPath && route.Sight != routing.SightProjectSettings ||
		answersIssue(route.Shape) || refusesOverIssues(route.Shape, status) {
		return body, nil
	}
	misses, err := CallerMissesProject(ctx, s.Deps.Store.Pool)
	if err != nil {
		slog.WarnContext(ctx, "dispatch: omit the reason of a kept refusal whose reader is unverified", "route", RouteName(ctx), "error", err)
	} else if !misses {
		return body, nil
	}
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &refusal); err != nil {
		return nil, fmt.Errorf("decode a kept refusal: %w", err)
	}
	refusal.Error = keptRefusalText
	alone, err := json.Marshal(refusal)
	return append(alone, '\n'), err
}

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
