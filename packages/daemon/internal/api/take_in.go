package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type TakeInRequest struct {
	GrantID         string `json:"grantId"`
	Issue           string `json:"issue"`
	Parent          string `json:"parent"`
	IncludeChildren bool   `json:"includeChildren"`
	Task            string `json:"task,omitempty"`
	Operation       string `json:"operation,omitempty"`
}

type TakeInResponse struct {
	Operation string             `json:"operation"`
	State     record.TakeInState `json:"state"`
	Code      string             `json:"code,omitempty"`
	Message   string             `json:"message,omitempty"`
}

const AnswerTakeIn AnswerID = "take-in"

func (s *server) takeIn(w http.ResponseWriter, r *http.Request) {
	var req TakeInRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", req.GrantID}, field{"issue", req.Issue}, field{"parent", req.Parent}) {
		return
	}
	grant, ok := s.architectGrant(w, r, req.GrantID)
	if !ok || !s.issueOfOwnProject(w, r, req.Issue) || !s.issueOfOwnProject(w, r, req.Parent) {
		return
	}
	machine, supervised := s.supervisor.Machine(grant.Claim)
	if !supervised {
		s.writeFailure(w, r, http.StatusForbidden, "GRANT_REVOKED", grantRevoked)
		return
	}
	architect := machine.Claim()
	if architect.Session == "" || !s.grants.StillMatches(grant, architect) {
		s.writeFailure(w, r, http.StatusForbidden, "GRANT_REVOKED", grantRevoked)
		return
	}
	if req.Operation == "" {
		req.Operation = uuid.NewString()
	} else if !validUUID(req.Operation) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_OPERATION", "operation must be a UUID")
		return
	} else {
		req.Operation = strings.ToLower(req.Operation)
	}
	parent, err := s.recordedIssue(r.Context(), req.Parent)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the proposed parent")
		return
	}
	if parent == nil || parent.Tree != grant.Tree {
		s.writeFailure(w, r, http.StatusForbidden, "ISSUE_OUTSIDE_TREE", req.Parent+" is not in the architect's tree")
		return
	}
	owned, err := s.owns(r.Context(), grant, *parent)
	if s.notOwned(w, r, parent, owned, err) {
		return
	}
	if s.answerTakeIn(w, r, req, grant, architect.Session, false) {
		return
	}
	if s.dispatch == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "DISPATCH_UNAVAILABLE", "Dispatch is unavailable")
		return
	}
	read := s.cachedIssueReader("take_in")
	issue, found := read(w, r, req.Issue)
	if !found {
		return
	}
	fact := intake.TakeIn{Issue: issue, Operation: req.Operation, Tree: grant.Tree, Parent: req.Parent,
		Session: architect.Session, Architect: grant.Claim, Task: req.Task, IncludeChildren: req.IncludeChildren}
	if issue.Status != record.DoneStatus {
		for key := intake.ParentKey(issue.Parent); key != "" && claim.ProjectOfKey(key) == claim.ProjectOfKey(req.Issue); {
			if key == req.Issue || slices.Contains(fact.Chain, key) {
				s.writeFailure(w, r, http.StatusConflict, "ISSUE_CHANGED", "Dispatch returned a cycle above "+req.Issue)
				return
			}
			fact.Chain = append(fact.Chain, key)
			ancestor, ok := read(w, r, key)
			if !ok {
				return
			}
			key = intake.ParentKey(ancestor.Parent)
		}
		fact.Descendants, ok = s.takeInDescendants(w, r, issue.Key, req.IncludeChildren, read)
		if !ok {
			return
		}
	}
	if !s.factTaken(w, r, "take-in:"+req.Operation, fact) {
		return
	}
	s.answerTakeIn(w, r, req, grant, architect.Session, true)
}

func (s *server) takeInDescendants(w http.ResponseWriter, r *http.Request, key string, include bool, read issueReader) ([]dispatch.Issue, bool) {
	seen := map[string]bool{key: true}
	queue := []string{key}
	var open []dispatch.Issue
	for len(queue) > 0 {
		parent := queue[0]
		queue = queue[1:]
		children, err := s.dispatch.IssueChildren(r.Context(), parent)
		if err != nil {
			s.logRequestFailure(r, err, "api: take-in child read", "issue", parent)
			s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_FAILED", fmt.Sprintf("could not read the children of %s: %v", parent, err))
			return nil, false
		}
		for _, child := range children {
			if seen[child.Key] {
				continue
			}
			seen[child.Key] = true
			queue = append(queue, child.Key)
			if child.Status == record.DoneStatus {
				continue
			}
			issue := dispatch.Issue{Key: child.Key, Parent: new(parent), Status: child.Status}
			if include && claim.ProjectOfKey(child.Key) == claim.ProjectOfKey(key) {
				var ok bool
				if issue, ok = read(w, r, child.Key); !ok {
					return nil, false
				}
			}
			open = append(open, issue)
		}
	}
	return open, true
}

func (s *server) answerTakeIn(w http.ResponseWriter, r *http.Request, req TakeInRequest, grant credential.Grant, session string, applied bool) bool {
	var take *record.TakeIn
	err := store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		take, err = s.records.TakeIn(ctx, tx, req.Operation)
		return err
	})
	if err != nil {
		s.logRequestFailure(r, err, "api: read take-in", "operation", req.Operation)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the take-in")
		return true
	}
	answer := TakeInResponse{Operation: req.Operation, State: record.TakeInTaken}
	if take == nil {
		if !applied {
			return false
		}
		recorded, err := s.recordedIssue(r.Context(), req.Issue)
		if err != nil || recorded == nil || recorded.Tree != grant.Tree {
			s.writeFailure(w, r, http.StatusConflict, "ISSUE_CHANGED", "no take-in was reserved and the issue is not in the architect's tree")
			return true
		}
	} else {
		if take.Issue != req.Issue || take.Parent != req.Parent || take.Tree != grant.Tree || take.Session != session ||
			take.Task != req.Task || take.IncludeChildren != req.IncludeChildren {
			s.writeFailure(w, r, http.StatusConflict, "OPERATION_REUSED", "the operation belongs to a different take-in request")
			return true
		}
		answer.State, answer.Code, answer.Message = take.State, take.RefusalCode, take.RefusalMessage
	}
	s.writeAnswer(w, r, AnswerTakeIn, http.StatusOK, answer)
	return true
}
