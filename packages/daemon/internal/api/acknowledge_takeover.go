package api

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// AcknowledgeTakeoverRequest's Revision is a pointer because revision 0 (no takeover yet) is a
// value the manager must name, so only an absent field is missing.
type AcknowledgeTakeoverRequest struct {
	GrantID   string  `json:"grantId"`
	Issue     string  `json:"issue"`
	Tree      string  `json:"tree"`
	Parent    string  `json:"parent,omitempty"`
	Revision  *uint64 `json:"revision"`
	Operation string  `json:"operation"`
}

type AcknowledgeTakeoverResponse struct {
	Operation string `json:"operation"`
	State     string `json:"state"`
	Message   string `json:"message,omitempty"`
}

const AnswerAcknowledgeTakeover AnswerID = "acknowledge-takeover"

const acknowledgementRecorded = "acknowledged"

func (s *server) acknowledgeTakeover(w http.ResponseWriter, r *http.Request) {
	var req AcknowledgeTakeoverRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", req.GrantID}, field{"issue", req.Issue}, field{"tree", req.Tree}, field{"operation", req.Operation}) {
		return
	}
	if req.Revision == nil {
		s.requireFailureFields(w, r, field{"revision", ""})
		return
	}
	grant, ok := s.architectGrant(w, r, req.GrantID)
	if !ok || !s.issueOfOwnProject(w, r, req.Issue) || !s.issueOfOwnProject(w, r, req.Tree) ||
		req.Parent != "" && !s.issueOfOwnProject(w, r, req.Parent) {
		return
	}
	if !validUUID(req.Operation) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_OPERATION", "operation must be a UUID")
		return
	}
	req.Operation = strings.ToLower(req.Operation)
	machine, holds := s.claimHolds(grant)
	if !holds || machine.Claim().Session == "" {
		s.writeFailure(w, r, http.StatusForbidden, "GRANT_REVOKED", grantRevoked)
		return
	}
	architect := machine.Claim()
	if s.dispatch == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "DISPATCH_UNAVAILABLE", "Dispatch is unavailable")
		return
	}
	read := s.cachedIssueReader("acknowledge_takeover")
	issue, found := read(w, r, req.Issue)
	if !found {
		return
	}
	chain, ok := s.takeInChain(w, r, issue, read)
	if !ok {
		return
	}
	children, ok := s.takeInDescendants(w, r, issue.Key, false, read)
	if !ok {
		return
	}
	fact := intake.TakeoverAcknowledged{Revision: *req.Revision, TakeIn: intake.TakeIn{
		Issue: issue, Tree: req.Tree, Parent: req.Parent, Operation: req.Operation,
		Architect: grant.Claim, Session: architect.Session, Chain: chain, Descendants: children,
	}}
	// A retry must read the revision again; another takeover may have settled since this acknowledgement.
	if !s.factTaken(w, r, "acknowledge-takeover:"+uuid.NewString(), fact) {
		return
	}
	state, err := store.ReadOnly(r.Context(), s.pool, "read takeover "+req.Operation, func(ctx context.Context, tx pgx.Tx) (string, error) {
		take, err := s.records.TakeIn(ctx, tx, req.Operation)
		if err != nil {
			return "", err
		}
		if take != nil {
			return string(take.State), nil
		}
		found, err := record.TakeoverAcknowledgedBy(ctx, tx, req.Operation, architect.Session)
		if err == nil && !found {
			err = pgx.ErrNoRows
		}
		return acknowledgementRecorded, err
	})
	if err != nil {
		s.logRequestFailure(r, err, "api: read acknowledgement", "operation", req.Operation)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the takeover acknowledgement")
		return
	}
	answer := AcknowledgeTakeoverResponse{Operation: req.Operation, State: state}
	if key, ok := grant.Claim.IssueKey(); answer.State != string(record.TakeInRefused) && ok &&
		(key == issue.Key || slices.ContainsFunc(children, func(child dispatch.Issue) bool { return child.Key == key })) {
		answer.Message = "When the takeover settles, your architect claim ends and its session is forgotten."
	}
	s.writeAnswer(w, r, AnswerAcknowledgeTakeover, http.StatusOK, answer)
}
