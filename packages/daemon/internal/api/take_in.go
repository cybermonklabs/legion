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
	GrantID         string   `json:"grantId"`
	Issue           string   `json:"issue"`
	Parent          string   `json:"parent,omitempty"`
	IncludeChildren bool     `json:"includeChildren"`
	Task            string   `json:"task,omitempty"`
	Tasks           []string `json:"tasks,omitempty"`
	Operation       string   `json:"operation,omitempty"`
}

type TakeInResponse struct {
	Operation string             `json:"operation"`
	State     record.TakeInState `json:"state"`
	Kind      record.TakeInKind  `json:"kind,omitempty"`
	Code      string             `json:"code,omitempty"`
	Message   string             `json:"message,omitempty"`
}

const AnswerTakeIn AnswerID = "take-in"

func (s *server) takeIn(w http.ResponseWriter, r *http.Request) {
	var req TakeInRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", req.GrantID}, field{"issue", req.Issue}) {
		return
	}
	if len(req.Tasks) > 0 && (req.Parent != "" || req.IncludeChildren || req.Task != "") {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_TASK_CLAIM", "tasks cannot be used with parent, includeChildren or task")
		return
	}
	req.Tasks = intake.DistinctClaimTasks(req.Tasks)
	grant, ok := s.architectGrant(w, r, req.GrantID)
	if !ok || !s.issueOfOwnProject(w, r, req.Issue) || req.Parent != "" && !s.issueOfOwnProject(w, r, req.Parent) {
		return
	}
	machine, holds := s.claimHolds(grant)
	if !holds {
		s.writeFailure(w, r, http.StatusForbidden, "GRANT_REVOKED", grantRevoked)
		return
	}
	architect := machine.Claim()
	if architect.Session == "" {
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
	if s.pool == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "take-in records are unavailable")
		return
	}
	if req.Parent != "" && !s.takeInParent(w, r, grant, req.Parent) {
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
		Session: architect.Session, Architect: grant.Claim, Task: req.Task, Tasks: req.Tasks, IncludeChildren: req.IncludeChildren}
	if len(req.Tasks) == 0 && issue.Status != record.DoneStatus {
		fact.Chain, ok = s.takeInChain(w, r, issue, read)
		if !ok {
			return
		}
		fact.Descendants, ok = s.takeInDescendants(w, r, issue.Key, req.IncludeChildren, read)
		if !ok {
			return
		}
	}
	event := "take-in:" + req.Operation
	if len(req.Tasks) > 0 {
		event = "task-claim:" + req.Operation
	}
	if !s.factTaken(w, r, event, fact) {
		return
	}
	s.answerTakeIn(w, r, req, grant, architect.Session, true)
}

func (s *server) takeInParent(w http.ResponseWriter, r *http.Request, grant credential.Grant, key string) bool {
	parent, err := store.ReadOnly(r.Context(), s.pool, "read take-in parent "+key, func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		issue, err := s.records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return nil, err
		}
		managing, err := record.ReadManagingTree(ctx, s.records, tx, *issue)
		if err != nil || managing != grant.Tree {
			return nil, err
		}
		return issue, nil
	})
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the proposed parent")
		return false
	}
	if parent == nil {
		s.writeFailure(w, r, http.StatusForbidden, "ISSUE_OUTSIDE_TREE", key+" is not in the architect's tree")
		return false
	}
	owned, err := s.owns(r.Context(), grant, *parent)
	return !s.notOwned(w, r, parent, owned, err)
}

func (s *server) takeInChain(w http.ResponseWriter, r *http.Request, issue dispatch.Issue, read issueReader) ([]string, bool) {
	var chain []string
	for key := intake.ParentKey(issue.Parent); key != "" && claim.KeyOfProject(claim.ProjectOfKey(issue.Key), key); {
		if key == issue.Key || slices.Contains(chain, key) {
			s.writeFailure(w, r, http.StatusConflict, "ISSUE_CHANGED", "Dispatch returned a cycle above "+issue.Key)
			return nil, false
		}
		chain = append(chain, key)
		ancestor, ok := read(w, r, key)
		if !ok {
			return nil, false
		}
		key = intake.ParentKey(ancestor.Parent)
	}
	return chain, true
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
			if include && claim.KeyOfProject(claim.ProjectOfKey(key), child.Key) {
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
	type reservation struct {
		take  *record.TakeIn
		tasks *record.TaskClaim
	}
	got, err := store.ReadOnly(r.Context(), s.pool, "read take-in "+req.Operation, func(ctx context.Context, tx pgx.Tx) (reservation, error) {
		take, err := s.records.TakeIn(ctx, tx, req.Operation)
		if err != nil || take != nil {
			return reservation{take: take}, err
		}
		tasks, err := s.records.TaskClaim(ctx, tx, req.Operation)
		return reservation{tasks: tasks}, err
	})
	if err != nil {
		s.logRequestFailure(r, err, "api: read take-in", "operation", req.Operation)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the take-in")
		return true
	}
	subset := len(req.Tasks) > 0
	take := got.take
	if claimed := got.tasks; claimed != nil {
		if !claimed.Matches(req.Issue, grant.Tree, session, grant.Claim, req.Tasks) {
			s.writeFailure(w, r, http.StatusConflict, "OPERATION_REUSED", "the operation belongs to a different take-in request")
			return true
		}
		s.writeAnswer(w, r, AnswerTakeIn, http.StatusOK, TakeInResponse{Operation: claimed.Operation, Kind: record.TakeInKindSubset,
			State: claimed.State, Code: claimed.RefusalCode, Message: claimed.RefusalMessage})
		return true
	}
	if subset && take != nil {
		s.writeFailure(w, r, http.StatusConflict, "OPERATION_REUSED", "the operation belongs to a different take-in request")
		return true
	}
	answer := TakeInResponse{Operation: req.Operation, State: record.TakeInTaken, Kind: record.TakeInKindTakeIn}
	if take == nil {
		if !applied {
			return false
		}
		if subset {
			s.writeFailure(w, r, http.StatusConflict, "ISSUE_CHANGED", "no subset claim was recorded")
			return true
		}
		managing, takeover, err := managingTakeInAnswer(r.Context(), s, req.Issue)
		if err != nil || managing != grant.Tree {
			s.writeFailure(w, r, http.StatusConflict, "ISSUE_CHANGED", "no take-in was reserved and the issue is not in the architect's tree")
			return true
		}
		if takeover {
			answer.Kind = record.TakeInKindTakeover
		}
	} else {
		if take.Issue != req.Issue || take.Parent != req.Parent || take.Tree != grant.Tree || take.State != record.TakeInAcknowledged &&
			(take.Session != session || take.Task != req.Task || take.IncludeChildren != req.IncludeChildren) {
			s.writeFailure(w, r, http.StatusConflict, "OPERATION_REUSED", "the operation belongs to a different take-in request")
			return true
		}
		if take.State == record.TakeInAcknowledged {
			if !applied {
				return false
			}
			managing, _, err := managingTakeInAnswer(r.Context(), s, req.Issue)
			if err != nil || managing != grant.Tree {
				s.writeFailure(w, r, http.StatusConflict, "ISSUE_CHANGED", "the acknowledgement did not reserve this takeover")
				return true
			}
			answer.Kind = record.TakeInKindTakeover
		} else {
			answer.Kind, answer.State, answer.Code, answer.Message = take.Kind, take.State, take.RefusalCode, take.RefusalMessage
		}
	}
	s.writeAnswer(w, r, AnswerTakeIn, http.StatusOK, answer)
	return true
}

func managingTakeInAnswer(ctx context.Context, s *server, issue string) (string, bool, error) {
	type management struct {
		tree     string
		takeover bool
	}
	got, err := store.ReadOnly(ctx, s.pool, "read managing tree of "+issue, func(ctx context.Context, tx pgx.Tx) (management, error) {
		recorded, err := s.records.Issue(ctx, tx, issue)
		if err != nil {
			return management{}, err
		}
		managers, err := s.records.IssueManagers(ctx, tx, []string{issue})
		if err != nil {
			return management{}, err
		}
		if manager, found := managers[issue]; found {
			return management{tree: manager.Tree, takeover: true}, nil
		}
		if recorded == nil {
			return management{}, nil
		}
		revision, err := s.records.ManagementRevision(ctx, tx, issue)
		return management{tree: recorded.Tree, takeover: revision > 0}, err
	})
	return got.tree, got.takeover, err
}
