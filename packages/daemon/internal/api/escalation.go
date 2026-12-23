package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// EscalateRequest is `POST /legion/v1/escalations`' body (entry 20261130065724, architect-escalation):
// an architect's grant; RequestID, the UUID the architect's call names itself by, which the call
// keeps across its retries; and Reason, the architect's words and evidence for what it needs of
// the controller: an action on an agent, or a move of a tree to the backlog.
type EscalateRequest struct {
	GrantID   string `json:"grantId"`
	RequestID string `json:"requestId"`
	Reason    string `json:"reason"`
}

const escalationSource = "architect-escalation"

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
	row, err := record.NewOutboxRow(grant.Issue, record.ControllerNotice{Kind: record.ArchitectEscalationNotice,
		Role: claim.RoleArchitect, Reason: req.Reason}, s.now().UTC())
	if err != nil {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ESCALATION", err.Error())
		return
	}
	request := string(grant.Claim) + ":" + strings.ToLower(req.RequestID)
	if err := s.enqueueOnce(r.Context(), escalationSource, request, row); err != nil {
		s.logRequestFailure(r, err, "api: queue an architect's escalation to the controller", "issue", grant.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "ESCALATION_UNAVAILABLE", "could not queue the escalation to the controller")
		return
	}
	s.writeAnswer(w, r, AnswerEmptyObject, http.StatusOK, EmptyResponse{})
}

func (s *server) enqueueOnce(ctx context.Context, source, request string, row record.OutboxRow) error {
	return store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := s.records.MarkProcessed(ctx, tx, source, request)
		if err != nil || !fresh {
			return err
		}
		return s.records.Enqueue(ctx, tx, row)
	})
}
