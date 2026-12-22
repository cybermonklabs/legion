package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

type subWorkflowTakeInChild struct {
	Child       string `json:"child" required:"true"`
	Task        string `json:"task" required:"true"`
	BlockID     string `json:"block_id" required:"true"`
	ManagerRole string `json:"manager_role" required:"true"`
}

// The terms outlive the HTTP request key. A retry compares the management intent,
// including the task and role, not just the issues it affected.
type subWorkflowTakeInTerms struct {
	Parent     string                   `json:"parent"`
	Tree       string                   `json:"tree"`
	Session    string                   `json:"session"`
	Generation int64                    `json:"generation"`
	Children   []subWorkflowTakeInChild `json:"children"`
}

var subWorkflowManagerRole = regexp.MustCompile(legionclaim.RolePattern)

func (s *server) takeInSubWorkflow(w http.ResponseWriter, r *http.Request, writer issueWriter, body issueTakeInInput) {
	key := r.PathValue("key")
	parent, _, err := parseIssueParent(body.Parent)
	operation, opErr := uuid.Parse(body.Operation)
	if err != nil || opErr != nil || parent == nil || *parent != key || body.Generation == nil || *body.Generation < 0 || len(body.Children) == 0 ||
		!dispatchtext.IsIssueKey(body.Tree) || strings.TrimSpace(body.Session) == "" || len(body.ExpectedParent) != 0 && string(body.ExpectedParent) != "null" ||
		body.ExpectedRevision != nil || len(body.Acknowledged) != 0 || body.BlockID != "" || body.IncludeChildren {
		writeError(w, r, apicode.InvalidIssue, "sub_workflow needs the parent named in the path, its tree and generation, a session, an operation UUID and children")
		return
	}
	children := body.Children
	slices.SortFunc(children, func(a, b subWorkflowTakeInChild) int { return cmp.Compare(a.Child, b.Child) })
	for i, child := range children {
		if !dispatchtext.IsIssueKey(child.Child) || !subWorkflowTaskForm.MatchString(child.Task) ||
			strings.TrimSpace(child.BlockID) == "" || len(child.BlockID) > refs.MaxBlockNodeBytes || !subWorkflowManagerRole.MatchString(child.ManagerRole) {
			writeError(w, r, apicode.InvalidIssue, "each child needs its issue key, task, block_id and manager_role")
			return
		}
		if i > 0 && children[i-1].Child == child.Child {
			writeError(w, r, apicode.InvalidIssue, "a sub_workflow operation names each child once")
			return
		}
	}
	terms := subWorkflowTakeInTerms{Parent: key, Tree: body.Tree, Session: body.Session, Generation: *body.Generation, Children: children}
	answer, err := s.writeSubWorkflowTakeIn(r.Context(), writer, operation.String(), terms)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) writeSubWorkflowTakeIn(ctx context.Context, writer issueWriter, operation string, terms subWorkflowTakeInTerms) (issueTakeInAnswer, error) {
	var answer issueTakeInAnswer
	project := legionProjectOf(terms.Parent)
	if !writer.provesProjectDaemon(project) {
		return answer, takeInDaemonRefusal(terms.Parent)
	}
	encoded, err := json.Marshal(terms)
	if err != nil {
		return answer, err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return answer, err
	}
	defer tx.Rollback(ctx)
	if err := lockIssueDependencyWrite(ctx, tx, project, project, issueWaitsInput{}, terms.Parent); err != nil {
		return answer, err
	}
	var same bool
	var replay model.TakeInReceipt
	err = tx.QueryRow(ctx, `select terms = $2::jsonb, receipt from issue_sub_workflow_operations where operation = $1::uuid`, operation, encoded).Scan(&same, &replay)
	if err == nil {
		if !same {
			return answer, errorf(apicode.TakeInOperationReused, "operation %s already has different terms", operation)
		}
		answer.Issue, err = s.loadIssue(ctx, tx, terms.Parent)
		answer.TakenIn = replay
		return answer, err
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return answer, err
	}

	chain, err := refs.IssueAuthorityAncestors(ctx, tx, terms.Parent)
	if err != nil {
		return answer, err
	}
	owners := make([]store.Owner, 0, len(chain)+len(terms.Children))
	for _, ancestor := range chain {
		owners = append(owners, store.IssueOwner(ancestor))
	}
	keys := make([]string, 0, len(terms.Children))
	for _, child := range terms.Children {
		if legionProjectOf(child.Child) != project {
			return answer, errorf(apicode.TakeInNotPermitted, "%s is not in the declaring issue's project", child.Child)
		}
		if slices.Contains(chain, child.Child) {
			return answer, errorf(apicode.ParentCycle, "moving %s under %s's authority would make a cycle", child.Child, terms.Parent)
		}
		owners = append(owners, store.IssueOwner(child.Child))
		keys = append(keys, child.Child)
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return answer, err
	}
	parent, err := s.loadIssue(ctx, tx, terms.Parent)
	if err != nil {
		return answer, err
	}
	scope, err := readChildStatusScope(ctx, tx, parent.Key, parent.Parent, nil, terms.Session)
	if err != nil {
		return answer, err
	}
	if parent.SubWorkflowView || scope.root != terms.Tree {
		return answer, errorf(apicode.TakeInNotPermitted, "%s is not a declaring issue in Legion tree %s", parent.Key, terms.Tree)
	}
	var treeClosed bool
	if err := tx.QueryRow(ctx, `select status = 'done' from issues where key = $1`, terms.Tree).Scan(&treeClosed); err != nil {
		return answer, err
	}
	if parent.Status == "done" || treeClosed {
		return answer, errorf(apicode.IssueClosed, "%s or its receiving tree is closed", parent.Key)
	}
	if err := checkSubWorkflowChildren(ctx, tx, project, keys); err != nil {
		return answer, err
	}
	rows, err := tx.Query(ctx, `
		insert into issue_managers (issue_key, tree, authority_parent, revision, operation)
		select child, $1, $2, 1, $3::uuid from unnest($4::text[]) child
		on conflict (issue_key) do update set tree = excluded.tree, authority_parent = excluded.authority_parent,
			revision = issue_managers.revision + 1, operation = excluded.operation
		returning issue_key, revision
	`, terms.Tree, terms.Parent, operation, keys)
	if err != nil {
		return answer, err
	}
	children, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.SubWorkflowChildReceipt, error) {
		var child model.SubWorkflowChildReceipt
		err := row.Scan(&child.Child, &child.ManagementRevision)
		return child, err
	})
	if err != nil {
		return answer, err
	}
	slices.SortFunc(children, func(a, b model.SubWorkflowChildReceipt) int { return cmp.Compare(a.Child, b.Child) })
	receipt := model.TakeInReceipt{Operation: operation, Kind: model.TakeInKindSubWorkflow, Children: children}
	saved, err := json.Marshal(receipt)
	if err != nil {
		return answer, err
	}
	if _, err := tx.Exec(ctx, `insert into issue_sub_workflow_operations (operation, parent, terms, receipt) values ($1::uuid, $2, $3::jsonb, $4::jsonb)`, operation, terms.Parent, encoded, saved); err != nil {
		return answer, err
	}
	payload, err := newIssueEventPayload(ctx, tx, parent, model.ReferenceChanges{}, nil)
	if err != nil {
		return answer, err
	}
	payload.TakenIn = &receipt
	event, err := s.appendEvent(ctx, tx, issueOwner(parent.Key).event("issue.updated", writer.actor, payload))
	if err != nil {
		return answer, err
	}
	parent.LastSeq = event.Seq
	answer = issueTakeInAnswer{Issue: parent, TakenIn: receipt, Changed: true}
	if err := bindRequestKeyRecovery(ctx, tx, answer); err != nil {
		return issueTakeInAnswer{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return answer, err
	}
	s.publish(ctx, event)
	return answer, nil
}

func checkSubWorkflowChildren(ctx context.Context, tx pgx.Tx, project string, keys []string) error {
	rows, err := tx.Query(ctx, `
		select asked.key, i.project_key is not null and i.project_key = $1,
		       coalesce(i.status = 'done', false), i.claimed_by is not null,
		       exists (select from issue_sub_workflow_operations operation join issues declaring on declaring.key = operation.parent
		               where operation.operation = m.operation and declaring.status <> 'done')
		from unnest($2::text[]) asked(key)
		left join issues i on i.key = asked.key
		left join issue_managers m on m.issue_key = i.key
		order by asked.key
	`, project, keys)
	if err != nil {
		return fmt.Errorf("read the children to bind: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var member, closed, claimed, held bool
		if err := rows.Scan(&key, &member, &closed, &claimed, &held); err != nil {
			return err
		}
		switch {
		case !member:
			return errorf(apicode.TakeInNotPermitted, "%s is not an issue in the declaring issue's project", key)
		case closed:
			return errorf(apicode.IssueClosed, "%s is closed", key)
		case claimed || held:
			return errorf(apicode.TakeInHeld, "%s already has a claim or live sub_workflow operation", key)
		}
	}
	return rows.Err()
}
