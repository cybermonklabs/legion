package issues

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) patchIssueClaim(w http.ResponseWriter, r *http.Request, body PatchIssueV2Input) {
	claim, err := issueClaimOf(body.Claim)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if claim != nil {
		s.claimIssueAs(w, r, ClaimIssueInput{Actor: body.Actor, Force: claim.Force}, issueChangeForm)
		return
	}
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	s.releaseIssueClaimBy(w, r, releaser{actor: actor, human: human, named: body.Actor}, issueChangeForm)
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

var issueChangeForm = claimForm{advises: true, answer: func(applied claimApplied) any {
	return displaymodel.WithAdvice(IssuePatchAnswer{
		IssueChange: issuekit.IssueChange{IssuePatchAnswer: core.IssuePatchAnswer{Issue: applied.issue}},
	}, applied.advice)
}}

func (s *Server) claimAdvice(ctx context.Context, tx pgx.Tx, issue model.Issue, actor model.Actor, managed *bool) *displaymodel.WriteAdvice {
	advice := documentkit.Of(s.Server).WriteAdvice(ctx, tx, core.RouteName(ctx), issue.Key, actor, documentkit.AdviceAsks{}, issue.Status, "", false)
	if advice != nil {
		advice.LegionManagedStatus = managed
	}
	return advice
}
