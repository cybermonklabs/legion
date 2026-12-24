package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/escalation"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type EscalateRequest struct {
	GrantID   string `json:"grantId"`
	RequestID string `json:"requestId"`
	Reason    string `json:"reason"`
}

func (s *server) escalate(w http.ResponseWriter, r *http.Request) {
	var req EscalateRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", req.GrantID}, field{"requestId", req.RequestID}, field{"reason", req.Reason}) {
		return
	}
	if !validUUID(req.RequestID) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_REQUEST_ID", "requestId must be a UUID")
		return
	}
	grant, ok := s.architectGrant(w, r, req.GrantID)
	if !ok {
		return
	}
	recorded, owned, err := s.ownedIssue(r.Context(), grant.Issue, grant.Claim)
	if s.notOwned(w, r, recorded, owned, err) || s.notRecorded(w, r, recorded) {
		return
	}
	parent := escalation.ResolveParent(r.Context(), s.dispatch, s.dispatchProject, grant.Issue)
	var refusal *intake.Refusal
	err = store.Transact(r.Context(), s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		refusal, err = escalation.Route(ctx, tx, s.records, escalation.Request{Issue: recorded, By: grant.Claim,
			Reason: req.Reason, RequestID: strings.ToLower(req.RequestID), Hold: recorded.Hold, Parent: parent}, s.now().UTC())
		return err
	})
	if err != nil {
		s.logRequestFailure(r, err, "api: queue an architect's escalation", "issue", grant.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "ESCALATION_UNAVAILABLE", "could not queue the escalation")
		return
	}
	if refusal != nil {
		s.writeRefusal(w, r, refusal)
		return
	}
	s.writeAnswer(w, r, AnswerEmptyObject, http.StatusAccepted, EmptyResponse{})
}
