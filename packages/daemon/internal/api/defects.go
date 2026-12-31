package api

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchbody"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type DefectReportRequest struct {
	GrantID string `json:"grantId"`
	Issue   string `json:"issue"`
	Defect  string `json:"defect"`
	Head    string `json:"head"`
	Check   string `json:"check,omitempty"`
}

type DefectReportResponse struct {
	Defect     string `json:"defect"`
	State      string `json:"state"`
	NextChange uint64 `json:"nextChange"`
}

type DefectWithdrawRequest struct {
	GrantID string `json:"grantId"`
	Issue   string `json:"issue"`
	Defect  string `json:"defect"`
	Reason  string `json:"reason"`
}

type DefectWithdrawResponse struct {
	Defect string `json:"defect"`
	State  string `json:"state"`
}

func defectCheckInvalid(check string) string {
	switch {
	case len(check) > dispatchbody.MaxBlockIDBytes:
		return fmt.Sprintf("check is %d bytes and a block id holds at most %d", len(check), dispatchbody.MaxBlockIDBytes)
	case dispatchbody.BlockIDHoldsControl(check):
		return "check holds a control character, which no block id of a Dispatch document holds"
	}
	return ""
}

func (s *server) reportDefect(w http.ResponseWriter, r *http.Request) {
	var req DefectReportRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r, field{"grantId", req.GrantID}, field{"issue", req.Issue}) {
		return
	}
	if !claim.IsIssueKey(req.Issue) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ISSUE", "issue is not an issue key")
		return
	}
	if strings.TrimSpace(req.Defect) == "" {
		s.writeFailure(w, r, http.StatusBadRequest, "DEFECT_TEXT_REQUIRED",
			"defect is required: say what is wrong in the change, with its evidence; nothing was recorded")
		return
	}
	if over := record.CheckNewNotice(req.Defect, dispatch.DaemonSession(s.dispatchProject)); over != nil {
		if dispatchbody.IsDecisionBlock(over) {
			s.writeFailure(w, r, http.StatusBadRequest, "DEFECT_TEXT_DECISION_BLOCK", fmt.Sprintf(
				"the defect holds a decision block, which close-wait.md and the notices would carry where nobody can answer it: %s; nothing was recorded, so report it again stating what is wrong rather than asking", over))
			return
		}
		s.writeFailure(w, r, http.StatusBadRequest, "DEFECT_TEXT_TOO_LONG", fmt.Sprintf(
			"the defect makes a comment Dispatch refuses: %s; nothing was recorded, so report it again shorter", over))
		return
	}
	if !commitid.Valid(req.Head) {
		s.writeFailure(w, r, http.StatusBadRequest, "DEFECT_HEAD_REQUIRED",
			"head is required: the whole commit id of the pull request's head where you saw the defect, "+commitid.Words+"; nothing was recorded")
		return
	}
	if why := defectCheckInvalid(req.Check); why != "" {
		s.writeFailure(w, r, http.StatusBadRequest, "DEFECT_CHECK_INVALID", fmt.Sprintf(
			"%s: name the block id of the issue's check the defect is about, as its Verification document spells it; nothing was recorded", why))
		return
	}
	grant, ok := s.redeem(w, r, req.GrantID)
	if !ok {
		return
	}
	if grant.Controller || grant.Role != claim.RoleArchitect && req.Issue != grant.Issue {
		s.writeFailure(w, r, http.StatusForbidden, "DEFECT_CALLER_NOT_ALLOWED", fmt.Sprintf(
			"a phase worker reports a defect of its own issue alone, and the controller reports none; %s is no issue of this grant, and nothing was recorded", req.Issue))
		return
	}
	fact := intake.DefectReport{Issue: req.Issue, Role: grant.Role, By: grant.Claim, Text: req.Defect, Head: req.Head, Check: req.Check}
	answer, ok := s.applyDefectFact(w, r, "defects/report", fact)
	if !ok {
		return
	}
	s.writeAnswer(w, r, AnswerDefectReport, http.StatusOK, DefectReportResponse{
		Defect: strconv.FormatInt(answer.Defect, 10), State: string(answer.State), NextChange: answer.NextChange})
}

func (s *server) withdrawDefect(w http.ResponseWriter, r *http.Request) {
	var req DefectWithdrawRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) ||
		!s.requireFailureFields(w, r, field{"grantId", req.GrantID}, field{"issue", req.Issue}, field{"defect", req.Defect}) {
		return
	}
	if !claim.IsIssueKey(req.Issue) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ISSUE", "issue is not an issue key")
		return
	}
	if strings.TrimSpace(req.Reason) == "" {
		s.writeFailure(w, r, http.StatusBadRequest, "DEFECT_REASON_REQUIRED",
			"reason is required: close-wait.md names the withdrawn defect with it; nothing was withdrawn")
		return
	}
	if over := record.CheckNewNotice(req.Reason, dispatch.DaemonSession(s.dispatchProject)); over != nil {
		if dispatchbody.IsDecisionBlock(over) {
			s.writeFailure(w, r, http.StatusBadRequest, "DEFECT_REASON_DECISION_BLOCK", fmt.Sprintf(
				"the reason holds a decision block, which close-wait.md would carry where nobody can answer it: %s; nothing was withdrawn, so withdraw it again stating why rather than asking", over))
			return
		}
		s.writeFailure(w, r, http.StatusBadRequest, "DEFECT_REASON_TOO_LONG", fmt.Sprintf(
			"the reason makes a comment Dispatch refuses: %s; nothing was withdrawn, so withdraw it again with a shorter reason", over))
		return
	}
	grant, ok := s.redeem(w, r, req.GrantID)
	if !ok {
		return
	}
	if grant.Controller || grant.Role != claim.RoleArchitect {
		s.writeFailure(w, r, http.StatusForbidden, "DEFECT_WITHDRAW_NOT_OWNER", fmt.Sprintf(
			"only the architect that owns %s by the rule of sign_off withdraws a defect of it; nothing was withdrawn", req.Issue))
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(req.Defect), 10, 64)
	if err != nil || id <= 0 {
		s.refuseUnheldDefect(w, r, req.Issue, req.Defect)
		return
	}
	fact := intake.DefectWithdrawal{Issue: req.Issue, Defect: id, Reason: req.Reason, By: grant.Claim}
	if !s.readUnmergedHeadWork(w, r, &fact) {
		return
	}
	answer, ok := s.applyDefectFact(w, r, "defects/withdraw", fact)
	if !ok {
		return
	}
	s.writeAnswer(w, r, AnswerDefectWithdraw, http.StatusOK, DefectWithdrawResponse{Defect: strconv.FormatInt(answer.Defect, 10), State: string(answer.State)})
}

func (s *server) readUnmergedHeadWork(w http.ResponseWriter, r *http.Request, fact *intake.DefectWithdrawal) bool {
	if s.pool == nil || s.records == nil {
		return true
	}
	unmerged, err := store.ReadOnly(r.Context(), s.pool, "read whether the defect to withdraw is an unmerged_head reason",
		func(ctx context.Context, tx pgx.Tx) (bool, error) {
			defect, err := s.records.Defect(ctx, tx, fact.Issue, fact.Defect)
			return err == nil && defect != nil && defect.Kind == record.DefectKindUnmergedHead, err
		})
	if err != nil {
		s.logRequestFailure(r, err, "api: read the defect to withdraw", "issue", fact.Issue, "defect", fact.Defect)
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", "could not read the defect to withdraw; nothing was withdrawn")
		return false
	}
	if !unmerged {
		return true
	}
	reader, ok := s.dispatch.(interface {
		WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error)
		IssuePullRequests(context.Context, string) ([]dispatch.IssuePullRequest, error)
	})
	if !ok {
		s.writeFailure(w, r, http.StatusInternalServerError, "DISPATCH_UNAVAILABLE", "Dispatch is unavailable")
		return false
	}
	snapshot, err := reader.WorkflowSnapshot(r.Context(), fact.Issue)
	var credited []dispatch.IssuePullRequest
	if err == nil {
		credited, err = reader.IssuePullRequests(r.Context(), fact.Issue)
	}
	if err != nil {
		s.logRequestFailure(r, err, "api: read Dispatch's pull requests of an issue to withdraw an unmerged_head reason", "issue", fact.Issue)
		s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_READ_FAILED", fmt.Sprintf(
			"the withdrawal of an unmerged_head reason reads Dispatch's record of the pull requests of %s, and that read failed: %v; nothing was withdrawn, so withdraw it again",
			fact.Issue, err))
		return false
	}
	fact.Work, fact.Credited = &snapshot, credited
	return true
}

func (s *server) refuseUnheldDefect(w http.ResponseWriter, r *http.Request, issue, id string) {
	var open []record.Defect
	if s.pool != nil && s.records != nil {
		var err error
		if open, err = store.ReadOnly(r.Context(), s.pool, "read the open defects of an issue to name them",
			func(ctx context.Context, tx pgx.Tx) ([]record.Defect, error) {
				return s.records.LiveDefects(ctx, tx, issue)
			}); err != nil {
			s.logRequestFailure(r, err, "api: read the open defects of an issue", "issue", issue)
			s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", "could not read the open defects of the issue; nothing was withdrawn")
			return
		}
	}
	s.writeRefusal(w, r, intake.DefectNotFound(issue, id, open))
}

func (s *server) applyDefectFact(w http.ResponseWriter, r *http.Request, route string, fact intake.Fact) (intake.DefectAnswer, bool) {
	if s.pool == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "FACTS_UNAVAILABLE", "fact intake is unavailable")
		return intake.DefectAnswer{}, false
	}
	result, err := s.apply(r.Context(), "api", requestFactID(route), fact)
	if err != nil {
		s.logRequestFailure(r, err, "api: apply a call on a defect", "route", route)
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", "could not apply fact")
		return intake.DefectAnswer{}, false
	}
	if result.Refusal != nil {
		s.writeRefusal(w, r, result.Refusal)
		return intake.DefectAnswer{}, false
	}
	if result.Defect == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", "the workflow answered nothing of this call; nothing is known to be recorded")
		return intake.DefectAnswer{}, false
	}
	return *result.Defect, true
}
