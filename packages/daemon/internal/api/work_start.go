package api

import (
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (s *server) completeDesign(w http.ResponseWriter, r *http.Request, grant credential.Grant, issue record.Issue, architect supervise.Claim, req HandoffCompleteRequest, at time.Time) {
	if grant.Role != claim.RoleArchitect || !ownClaim(issue, claim.RoleArchitect, grant.Claim) {
		s.writeFailure(w, r, http.StatusForbidden, "DESIGN_OWNER_REQUIRED", "only this issue's architect can complete its design")
		return
	}
	if req.Commit != "" || req.Verdict != "" || req.CheckOpenedAt != nil || req.WakeAt != nil || req.LookID != "" ||
		req.PlanRating != nil || req.PlanReason != nil || req.ReturnTo != nil || len(req.FailedTasks) != 0 {
		s.writeFailure(w, r, http.StatusBadRequest, "DESIGN_COMPLETION_FIELDS", "a design completion takes a summary and a report, not a step, retro or check verdict")
		return
	}
	if !s.grants.StillMatches(grant, architect) {
		s.writeFailure(w, r, http.StatusForbidden, "GRANT_REVOKED", grantRevoked)
		return
	}
	if serving := architect.ServingRun(); grant.Tree != issue.Tree || (serving != 0 && serving != issue.ArchitectGeneration()) {
		s.writeFailure(w, r, http.StatusConflict, "DESIGN_COMPLETION_STALE", "the design completion is for an earlier run of the issue")
		return
	}
	if refusal := reportInvalid(req.Report); refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	start := record.WorkStart{At: at, Generation: issue.Generation, Claim: grant.Claim, Session: architect.Session, Summary: req.Summary, Report: req.Report}
	fact := intake.DesignCompleted{Issue: issue.Key, Generation: issue.Generation, Start: start}
	if issue.WorkStart == nil && len(s.steps) != 0 {
		if s.dispatch == nil {
			s.writeFailure(w, r, http.StatusServiceUnavailable, "DESIGN_APPROVAL_UNREAD", "Dispatch is unavailable to read the design approvals")
			return
		}
		basis, err := dispatch.ReadDesignStartBasis(r.Context(), s.dispatch, issue.Key)
		if err != nil {
			s.writeFailure(w, r, http.StatusServiceUnavailable, "DESIGN_APPROVAL_UNREAD", err.Error())
			return
		}
		if !s.grants.StillMatches(grant, architect) {
			s.writeFailure(w, r, http.StatusForbidden, "GRANT_REVOKED", grantRevoked)
			return
		}
		fact.Approvals = basis
	}
	key := handoffRecordKey(fmt.Sprintf("design:%s:%d:%s:%q:%q:%q", issue.Key, issue.Generation, grant.Claim, architect.Session, req.Summary, req.Report))
	if s.factTaken(w, r, key, fact) {
		s.writeAnswer(w, r, AnswerHandoffComplete, http.StatusOK, HandoffCompleteResponse{})
	}
}
