package issues

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func (s *Server) patchIssueClaim(w http.ResponseWriter, r *http.Request, body PatchIssueV2Input) {
	claim, err := issueClaimOf(body.Claim)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if claim != nil {
		s.claimIssueAs(w, r, ClaimIssueInput{Actor: body.Actor, Force: claim.Force}, claimChangeAnswer)
		return
	}
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	s.releaseIssueClaimBy(w, r, releaser{actor: actor, human: human, named: body.Actor}, claimChangeAnswer)
}

func issueClaimOf(sent json.RawMessage) (*IssueClaimInput, error) {
	if string(bytes.TrimSpace(sent)) == "null" {
		return nil, nil
	}
	claim := new(IssueClaimInput)
	if err := json.Unmarshal(sent, claim); err != nil || len(core.UndeclaredMembers(claim, sent)) != 0 {
		return nil, core.InputErrorf("claim", apicode.InvalidInput, "claim is an object that holds force at most, or null to release the issue")
	}
	return claim, nil
}

func claimChangeAnswer(applied claimApplied) any {
	answer := IssueChangeAnswer{IssueChange: issuekit.IssueChange{IssuePatchAnswer: core.IssuePatchAnswer{Issue: applied.issue}}}
	if applied.legionManagedStatus == nil {
		return answer
	}
	return displaymodel.WithRawAdvice(answer, displaymodel.ClaimAdvice{LegionManagedStatus: *applied.legionManagedStatus})
}
