package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type issueTakeInInput struct {
	Parent          json.RawMessage `json:"parent" required:"true"`
	ExpectedParent  json.RawMessage `json:"expected_parent" required:"true"`
	Tree            string          `json:"tree" required:"true"`
	Session         string          `json:"session" required:"true"`
	Operation       string          `json:"operation" required:"true" format:"uuid"`
	BlockID         string          `json:"block_id"`
	IncludeChildren bool            `json:"include_children"`
}

type issueTakeInWrite struct {
	expectedParent  *string
	tree            string
	session         string
	operation       string
	blockID         string
	includeChildren bool
}

type issueTakeInAnswer struct {
	Issue   model.Issue         `json:"issue"`
	TakenIn model.TakeInReceipt `json:"taken_in"`
	Changed bool                `json:"changed"`
}

func isIssueTakeInRoute(route apiRoute) bool {
	return route.Method == http.MethodPost && route.Pattern == "/api/v2"+issueTakeInPattern
}

func (s *server) gateIssueTakeIn(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if !isIssueTakeInRoute(route) {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("key")
		caller, _, err := s.optionalActor(r)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		if !s.requireIssueV2(w, r, key) {
			return
		}
		project, _ := s.callerProject(r)
		writer := issueWriter{actor: caller.Recorded(), credential: caller.Credential, callerProject: project}
		if !writer.provesProjectDaemon(legionProjectOf(key)) {
			s.writeHandlerError(w, r, takeInDaemonRefusal(key))
			return
		}
		handler(w, r)
	}
}

func (s *server) takeInIssue(w http.ResponseWriter, r *http.Request) {
	writer, err := s.requestWriter(r, nil)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	body := v2Body[issueTakeInInput](r)
	tree := strings.TrimSpace(body.Tree)
	if tree == "" {
		s.writeHandlerError(w, r, errorf(apicode.InvalidIssue, "tree is required: name the Legion root reserved by the daemon"))
		return
	}
	if len(body.Parent) == 0 || string(body.Parent) == "null" || strings.TrimSpace(body.Session) == "" || !isWriteID(body.Operation) {
		s.writeHandlerError(w, r, errorf(apicode.InvalidIssue, "take-in needs a parent key, an architect session and an operation UUID"))
		return
	}
	expected, provided, err := parseIssueParent(body.ExpectedParent)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !provided {
		s.writeHandlerError(w, r, errorf(apicode.InvalidIssue, "expected_parent is required; send null if the issue has no parent"))
		return
	}
	written, err := s.writeIssue(r.Context(), issueWriteCall{
		key: r.PathValue("key"), writer: writer, fields: updateIssueInput{Parent: body.Parent},
		takeIn: &issueTakeInWrite{expectedParent: expected, tree: tree, session: body.Session, operation: body.Operation,
			blockID: body.BlockID, includeChildren: body.IncludeChildren},
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, issueTakeInAnswer{Issue: written.issue, TakenIn: *written.takenIn, Changed: written.wrote})
}

func (s *server) replayIssueTakeIn(w http.ResponseWriter, _ *http.Request, answer issueTakeInAnswer, _ []byte) {
	WriteJSON(w, http.StatusOK, answer)
}

func takeInDaemonRefusal(key string) error {
	return errorf(apicode.TakeInNotPermitted, "only %s's proven project daemon can take it into a Legion tree", key)
}

// The dependency lock fixes the subtree. Owner locks keep its claims and role holders stable.
// The locks include closed descendants because another request could reopen them.
func (take issueTakeInWrite) decide(ctx context.Context, q queryer, writer issueWriter, issue model.Issue, parent *string, oldChain, descendants []string) (*model.TakeInReceipt, error) {
	if !writer.provesProjectDaemon(issue.Project) {
		return nil, takeInDaemonRefusal(issue.Key)
	}
	if legionProjectOf(*parent) != issue.Project {
		return nil, errorf(apicode.TakeInNotPermitted, "%s cannot join %s: the parent is in another project", issue.Key, *parent)
	}
	scope, err := readChildStatusScope(ctx, q, issue.Key, parent, nil, take.session)
	if err != nil {
		return nil, err
	}
	if !scope.managed() || scope.root == issue.Key {
		return nil, errorf(apicode.TakeInNotPermitted, "%s cannot join %s: the parent is not in a Legion tree", issue.Key, *parent)
	}
	if scope.root != take.tree {
		return nil, errorf(apicode.TakeInNotPermitted,
			"%s cannot join %s: the reserved tree is %s, but the receiving Legion root is %s", issue.Key, *parent, take.tree, scope.root)
	}
	receipt := &model.TakeInReceipt{Operation: take.operation, Session: take.session, BlockID: take.blockID, Tree: scope.root}
	if stringPointersEqual(issue.Parent, parent) {
		return receipt, nil
	}
	if !scope.architect {
		return nil, errorf(apicode.TakeInNotPermitted, "session %s does not hold the current architect role on %s's parent chain in the Legion tree", take.session, *parent)
	}
	if !stringPointersEqual(issue.Parent, take.expectedParent) {
		return nil, errorf(apicode.IssueChanged, "%s's parent changed since the take-in read", issue.Key)
	}
	var closed bool
	if err := q.QueryRow(ctx, `select status = 'done' from issues where key = $1`, scope.root).Scan(&closed); err != nil {
		return nil, fmt.Errorf("read the status of the receiving Legion tree %s: %w", scope.root, err)
	}
	if closed {
		return nil, errorf(apicode.IssueClosed, "the receiving Legion tree %s is closed", scope.root)
	}
	if issue.Claim != nil {
		return nil, takeInClaimRefusal(issue.Key, issue.Key, issue.Claim.Actor)
	}
	if err := refuseTakeInHolder(ctx, q, writer.callerProject, issue, descendants, oldChain); err != nil {
		return nil, err
	}
	if !take.includeChildren && len(descendants) > 0 {
		if err := refuseTakeInChildren(ctx, q, writer.callerProject, issue, descendants); err != nil {
			return nil, err
		}
	}
	return receipt, nil
}

func takeInClaimRefusal(issue, key string, claimant model.Actor) error {
	return errorf(apicode.TakeInHeld, "%s stays where it is: %s holds the Dispatch claim on %s", issue, claimHolder(claimant, ""), key)
}

func refuseTakeInHolder(ctx context.Context, q queryer, caller string, issue model.Issue, descendants, ancestors []string) error {
	var key, role, session, project string
	var claimant *model.Actor
	var private bool
	err := q.QueryRow(ctx, `
		select h.issue_key, h.role, h.session, h.claimed_by, h.project_key, p.visibility = 'private'
		from (
			select h.issue_key, h.role, h.session, null::jsonb as claimed_by, i.project_key
			from issue_role_session_holders h
			join issues i on i.key = h.issue_key
			where h.issue_key = $1
			   or (h.issue_key = any($2) and i.status <> 'done')
			   or (h.issue_key = any($3) and h.role = $4)
			union all
			select i.key, '', '', i.claimed_by, i.project_key
			from issues i
			where i.key = any($2) and i.status <> 'done' and i.claimed_by is not null
		) h
		join projects p on p.key = h.project_key
		order by h.claimed_by is null, h.issue_key, h.role, h.session
		limit 1
	`, issue.Key, descendants, ancestors, specWriterArchitectRole).Scan(&key, &role, &session, &claimant, &project, &private)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the take-in holders of %s: %w", issue.Key, err)
	}
	if !seesAnswerProject(ctx, caller, project, private) {
		return errorf(apicode.TakeInHeld, "%s stays where it is because an issue not visible to this credential has a holder", issue.Key)
	}
	if claimant != nil {
		return takeInClaimRefusal(issue.Key, key, *claimant)
	}
	return errorf(apicode.TakeInHeld, "%s stays where it is: %s on %s is held by session %s", issue.Key, role, key, session)
}

type takeInChild struct {
	key, project string
	private      bool
}

func refuseTakeInChildren(ctx context.Context, q queryer, caller string, issue model.Issue, descendants []string) error {
	rows, err := q.Query(ctx, `
		select i.key, i.project_key, p.visibility = 'private'
		from issues i join projects p on p.key = i.project_key
		where i.key = any($1) and i.status <> 'done'
		order by i.key
	`, descendants)
	if err != nil {
		return fmt.Errorf("read the open descendants of %s: %w", issue.Key, err)
	}
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (takeInChild, error) {
		var child takeInChild
		err := row.Scan(&child.key, &child.project, &child.private)
		return child, err
	})
	if err != nil {
		return fmt.Errorf("read the open descendants of %s: %w", issue.Key, err)
	}
	if len(open) == 0 {
		return nil
	}
	projectOf := func(child takeInChild) (string, bool) { return child.project, child.private }
	seen := seenByViewer(ctx, seenBy(ctx, caller, open, projectOf), projectOf)
	if len(seen) == 0 {
		return errorf(apicode.TakeInChildren, "%s has open descendants not visible to this credential. Send include_children to take them with it.", issue.Key)
	}
	keys := make([]string, len(seen))
	for i, child := range seen {
		keys[i] = child.key
	}
	return errorf(apicode.TakeInChildren, "%s has open descendants: %s. Send include_children to take them with it.", issue.Key, strings.Join(keys, ", "))
}
