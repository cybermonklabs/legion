package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/texts"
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

// escalationSource is the source an escalation's request is marked processed under
// (record.Store.MarkProcessed), as `<architect's claim>:<requestId>`, so one call queues one notice
// however often it arrives.
const escalationSource = "architect-escalation"

// escalate queues an architect's escalation to the project's controller: one controller notice of
// kind architect-escalation on the architect's own issue, with the architect's role and its words
// (record.ArchitectEscalationNotice), which the outbox publishes to the controller's role topic as
// an escalation. It takes an architect's grant alone (`403 ARCHITECT_REQUIRED`), whose claim is an
// architect of its own issue's tree now (architectOfRecord's rule: `403 ISSUE_OUTSIDE_TREE`, and
// `404 ISSUE_NOT_FOUND` where the daemon records no such issue), and it changes nothing but the
// outbox: the controller decides what to do, and acts with its own grant. The request's id and the
// notice are written in one transaction, so a request under an id the same claim already sent
// queues nothing and is answered the same.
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
	now := s.now().UTC()
	reason := texts.Carry(req.Reason, texts.OneAct, false)
	// A claim's grant names no session (credential.Grant.Session is a controller grant's), so the
	// words are the session the architect's claim records.
	session := ""
	if machine, holds := s.claimHolds(grant); holds {
		session = machine.Claim().Session
	}
	notice, err := record.ControllerNoticeOf(texts.ArchitectEscalationRecord{
		NoticeHead: texts.NoticeHead{Kind: texts.ArchitectEscalation, Issue: grant.Issue},
		Role:       claim.RoleArchitect, Reason: reason.Text,
		Words: map[string]texts.WordsMeta{"reason": {By: session, At: now, Rest: reason.Rest}},
	})
	if err != nil {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ESCALATION", err.Error())
		return
	}
	row, err := record.NewOutboxRow(grant.Issue, notice, now)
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
