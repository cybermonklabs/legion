package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// EscalateRequest sends the architect's reason to one destination. RequestID keeps a retry from
// sending the same escalation again.
type EscalateRequest struct {
	GrantID   string                  `json:"grantId"`
	RequestID string                  `json:"requestId"`
	Reason    string                  `json:"reason"`
	To        intake.EscalationTarget `json:"to"`
}

func (s *server) escalate(w http.ResponseWriter, r *http.Request) {
	var req EscalateRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", req.GrantID}, field{"requestId", req.RequestID}, field{"reason", req.Reason}, field{"to", string(req.To)}) {
		return
	}
	if !validUUID(req.RequestID) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_REQUEST_ID", "requestId must be a UUID")
		return
	}
	if !req.To.Valid() {
		s.writeRefusal(w, r, intake.InvalidEscalationTarget())
		return
	}
	grant, ok := s.architectGrant(w, r, req.GrantID)
	if !ok {
		return
	}
	if s.pool == nil || s.records == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read issue tree membership")
		return
	}
	var recorded *record.Issue
	var owned bool
	var refusal *intake.Refusal
	var readErr error
	now := s.now().UTC()
	err := store.Transact(r.Context(), s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if recorded, readErr = s.records.Issue(ctx, tx, grant.Issue); readErr != nil || recorded == nil {
			return readErr
		}
		if owned, readErr = record.ArchitectOfTree(ctx, s.records, tx, grant.Claim, *recorded); readErr != nil || !owned {
			return readErr
		}
		fresh, no, err := workflow.RouteEscalation(ctx, tx, s.records, workflow.Escalation{Issue: recorded, By: grant.Claim,
			To: req.To, Reason: req.Reason, RequestID: strings.ToLower(req.RequestID), Hold: recorded.Hold}, now)
		refusal = no
		if err != nil || !fresh {
			return err
		}
		return workflow.QueueEscalationControllerCopy(ctx, tx, s.records, grant.Issue, req.To,
			record.ControllerNotice{Kind: record.ArchitectEscalationNotice, Role: claim.RoleArchitect, Reason: req.Reason}, now)
	})
	if readErr != nil {
		s.notOwned(w, r, recorded, owned, readErr)
		return
	}
	if err != nil {
		s.logRequestFailure(r, err, "api: queue an architect's escalation", "issue", grant.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "ESCALATION_UNAVAILABLE", "could not queue the escalation")
		return
	}
	if s.notOwned(w, r, recorded, owned, nil) || s.notRecorded(w, r, recorded) {
		return
	}
	if refusal != nil {
		s.writeRefusal(w, r, refusal)
		return
	}
	s.writeAnswer(w, r, AnswerEmptyObject, http.StatusOK, EmptyResponse{})
}

// enqueueOnce atomically records a request's first handling and queues its outbox row.
func (s *server) enqueueOnce(ctx context.Context, source, request string, row record.OutboxRow) error {
	return store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := s.records.MarkProcessed(ctx, tx, source, request)
		if err != nil || !fresh {
			return err
		}
		return s.records.Enqueue(ctx, tx, row)
	})
}
