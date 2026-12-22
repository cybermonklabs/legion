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
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type issueTakeInInput struct {
	Parent          json.RawMessage `json:"parent,omitempty"`
	ExpectedParent  json.RawMessage `json:"expected_parent,omitempty"`
	Tree            string          `json:"tree" required:"true"`
	Session         string          `json:"session" required:"true"`
	Operation       string          `json:"operation" required:"true" format:"uuid"`
	BlockID         string          `json:"block_id"`
	BlockIDs        []string        `json:"block_ids,omitempty" minItems:"1" uniqueItems:"true"`
	Generation      int64           `json:"generation,omitempty" minimum:"1"`
	IncludeChildren bool            `json:"include_children"`
	Kind            string          `json:"kind,omitempty" enum:"take_in,subset" default:"take_in"`
}

type issueTakeInWrite struct {
	issueTransferTerms
	expectedParent *string
}

type issueTransferTerms struct {
	tree            string
	session         string
	operation       string
	blockID         string
	includeChildren bool
}

type issueTransfer struct {
	tree             string
	lockMoveDefaults func(context.Context, pgx.Tx, string) error
	decide           func(context.Context, pgx.Tx, issueTransferRead) (issueTransferPlan, error)
	recover          func(context.Context, *store.WriteBatch, model.Issue, model.TakeInReceipt) error
}

type issueTransferRead struct {
	writer         issueWriter
	issue          model.Issue
	parent         *string
	oldChain       []string
	descendants    []string
	receivingChain []string
}

type issueTransferPlan struct {
	receipt   *model.TakeInReceipt
	unchanged bool
	repo      *string
	write     func(context.Context, pgx.Tx) error
}

func (read issueTransferRead) checkIssue(ctx context.Context, tx pgx.Tx) error {
	if read.parent != nil {
		if err := validateIssueParent(ctx, tx, read.issue.Key, read.writer.callerProject, *read.parent); err != nil {
			return err
		}
	}
	if read.issue.ClosedAt != nil {
		return errorf(apicode.IssueClosed, "issue is closed")
	}
	return nil
}

func (terms issueTransferTerms) receipt(kind string) *model.TakeInReceipt {
	return &model.TakeInReceipt{Operation: terms.operation, Session: terms.session, BlockID: terms.blockID, Tree: terms.tree, Kind: kind}
}

func (terms issueTransferTerms) receivingParentScope(ctx context.Context, q queryer, issue model.Issue, parent string) (childStatusScope, error) {
	if legionProjectOf(parent) != issue.Project {
		return childStatusScope{}, errorf(apicode.TakeInNotPermitted, "%s cannot join %s: the parent is in another project", issue.Key, parent)
	}
	scope, err := readIssueTreeScope(ctx, q, childStatusScopeSQL, issue.Key, &parent, nil, terms.session, false)
	if err != nil {
		return childStatusScope{}, err
	}
	if !scope.managed() || scope.root == issue.Key {
		return childStatusScope{}, errorf(apicode.TakeInNotPermitted, "%s cannot join %s: the parent is not in a Legion tree", issue.Key, parent)
	}
	if scope.root != terms.tree {
		return childStatusScope{}, errorf(apicode.TakeInNotPermitted,
			"%s cannot join %s: the reserved tree is %s, but the receiving Legion root is %s", issue.Key, parent, terms.tree, scope.root)
	}
	return scope, nil
}

func receivingArchitectRefusal(session, parent string) error {
	return errorf(apicode.TakeInNotPermitted, "session %s does not hold the current architect role on %s's parent chain in the Legion tree", session, parent)
}

func checkReceivingTreeOpen(ctx context.Context, q queryer, tree string) error {
	var closed bool
	if err := q.QueryRow(ctx, `select status = 'done' from issues where key = $1`, tree).Scan(&closed); err != nil {
		return fmt.Errorf("read the status of the receiving Legion tree %s: %w", tree, err)
	}
	if closed {
		return errorf(apicode.IssueClosed, "the receiving Legion tree %s is closed", tree)
	}
	return nil
}

type issueTakeInAnswer struct {
	Issue   model.Issue         `json:"issue"`
	TakenIn model.TakeInReceipt `json:"taken_in"`
	Changed bool                `json:"changed"`
}

func isIssueTransferRoute(route apiRoute) bool {
	return route.Method == http.MethodPost &&
		(route.Pattern == "/api/v2"+issueTakeInPattern || route.Pattern == "/api/v2"+issueTakeoverPattern)
}

func (s *server) gateIssueTransfer(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if !isIssueTransferRoute(route) {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("key")
		caller, _, err := s.optionalActor(r)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		subset := route.Pattern == "/api/v2"+issueTakeInPattern && v2Body[issueTakeInInput](r).Kind == model.TakeInKindSubset
		if !subset && !s.requireIssueV2(w, r, key) {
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
	kind := body.Kind
	if kind != "" && kind != model.TakeInKindTakeIn && kind != model.TakeInKindSubset {
		s.writeHandlerError(w, r, errorf(apicode.InvalidIssue, "kind must be take_in or subset"))
		return
	}
	if strings.TrimSpace(body.Session) == "" || !isWriteID(body.Operation) ||
		(kind != model.TakeInKindSubset && (len(body.Parent) == 0 || string(body.Parent) == "null")) {
		s.writeHandlerError(w, r, errorf(apicode.InvalidIssue, "take-in needs an architect session and an operation UUID; kind take_in also needs a parent key"))
		return
	}
	if kind == model.TakeInKindSubset {
		answer, err := s.claimIssueSubset(r.Context(), r.PathValue("key"), tree, writer, body)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, answer)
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
	take := issueTakeInWrite{expectedParent: expected, issueTransferTerms: issueTransferTerms{
		tree: tree, session: body.Session, operation: body.Operation, blockID: body.BlockID, includeChildren: body.IncludeChildren,
	}}
	written, err := s.writeIssue(r.Context(), issueWriteCall{
		key: r.PathValue("key"), writer: writer, fields: updateIssueInput{Parent: body.Parent},
		transfer: &issueTransfer{tree: tree, decide: take.decide, recover: queueTakeInRecovery},
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, issueTakeInAnswer{Issue: written.issue, TakenIn: *written.transferReceipt, Changed: written.wrote})
}

func queueTakeInRecovery(ctx context.Context, b *store.WriteBatch, issue model.Issue, receipt model.TakeInReceipt) error {
	return queueRequestKeyRecovery(ctx, b, issueTakeInAnswer{Issue: issue, TakenIn: receipt, Changed: true})
}

func (s *server) issueTakeInReplay() keyedReplay {
	recoverAnswer := replayRecovered(s, s.replayIssueTakeIn)
	return func(w http.ResponseWriter, r *http.Request, held heldRequestKey, stored []byte) {
		if stored != nil {
			var point struct {
				TakenIn struct {
					Kind string `json:"kind"`
				} `json:"taken_in"`
			}
			if err := json.Unmarshal(held.recovery, &point); err != nil {
				s.writeHandlerError(w, r, fmt.Errorf("read the take-in recovery point: %w", err))
				return
			}
			if point.TakenIn.Kind != model.TakeInKindSubset {
				s.replayStoredAnswer(w, r, keyedRoute{}, held, false)
				return
			}
		}
		recoverAnswer(w, r, held, stored)
	}
}

func (s *server) replayIssueTakeIn(w http.ResponseWriter, _ *http.Request, answer issueTakeInAnswer, _ []byte) {
	if answer.TakenIn.Kind == "" {
		answer.TakenIn.Kind = model.TakeInKindTakeIn
	}
	if answer.TakenIn.Kind == model.TakeInKindSubset {
		answer.Changed = false
	}
	WriteJSON(w, http.StatusOK, answer)
}

func takeInDaemonRefusal(key string) error {
	return errorf(apicode.TakeInNotPermitted, "only %s's proven project daemon can take it into a Legion tree", key)
}

// The dependency lock fixes the subtree. Owner locks keep its claims and role holders stable.
// The locks include closed descendants because another request could reopen them.
func (take issueTakeInWrite) decide(ctx context.Context, tx pgx.Tx, read issueTransferRead) (issueTransferPlan, error) {
	if !read.writer.provesProjectDaemon(read.issue.Project) {
		return issueTransferPlan{}, takeInDaemonRefusal(read.issue.Key)
	}
	if err := read.checkIssue(ctx, tx); err != nil {
		return issueTransferPlan{}, err
	}
	issue, parent := read.issue, *read.parent
	scope, err := take.receivingParentScope(ctx, tx, issue, parent)
	if err != nil {
		return issueTransferPlan{}, err
	}
	receipt := take.receipt(model.TakeInKindTakeIn)
	if stringPointersEqual(issue.Parent, read.parent) {
		return issueTransferPlan{receipt: receipt, unchanged: true}, nil
	}
	if !scope.architect {
		return issueTransferPlan{}, receivingArchitectRefusal(take.session, parent)
	}
	if !stringPointersEqual(issue.Parent, take.expectedParent) {
		return issueTransferPlan{}, errorf(apicode.IssueChanged, "%s's parent changed since the take-in read", issue.Key)
	}
	if err := checkReceivingTreeOpen(ctx, tx, take.tree); err != nil {
		return issueTransferPlan{}, err
	}
	if issue.Claim != nil {
		return issueTransferPlan{}, takeInClaimRefusal(issue.Key, issue.Key, issue.Claim.Actor)
	}
	if err := refuseTakeInHolder(ctx, tx, read); err != nil {
		return issueTransferPlan{}, err
	}
	if !take.includeChildren && len(read.descendants) > 0 {
		if err := refuseTakeInChildren(ctx, tx, read.writer.callerProject, issue, read.descendants); err != nil {
			return issueTransferPlan{}, err
		}
	}
	return issueTransferPlan{receipt: receipt}, nil
}

func takeInClaimRefusal(issue, key string, claimant model.Actor) error {
	return errorf(apicode.TakeInHeld, "%s stays where it is: %s holds the Dispatch claim on %s", issue, claimHolder(claimant, ""), key)
}

func refuseTakeInHolder(ctx context.Context, q queryer, read issueTransferRead) error {
	return refuseTransferHolder(q.QueryRow(ctx, `
		select h.issue_key, h.role, h.session, h.claimed_by, p.key, p.visibility = 'private'
		from (
			select h.issue_key, h.role, h.session, null::jsonb as claimed_by, i.project_key
			from issue_role_session_holders h
			join issues i on i.key = h.issue_key
			left join issue_managers m on m.issue_key = i.key
			where (h.issue_key = $1
			   or (h.issue_key = any($2) and i.status <> 'done')
			   or (h.issue_key = any($3) and h.role = $4))
			  and (h.role <> $4 or not h.session = any(coalesce(m.replaced_sessions, '{}')))
			union all
			select i.key, '', '', i.claimed_by, i.project_key
			from issues i
			where i.key = any($2) and i.status <> 'done' and i.claimed_by is not null
		) h
		join projects p on p.key = h.project_key
		order by h.claimed_by is null, h.issue_key, h.role, h.session
		limit 1
	`, read.issue.Key, read.descendants, read.oldChain, specWriterArchitectRole), read)
}

func refuseTransferHolder(row pgx.Row, read issueTransferRead) error {
	var key, role, session, project string
	var claimant *model.Actor
	var private bool
	err := row.Scan(&key, &role, &session, &claimant, &project, &private)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the transfer holders of %s: %w", read.issue.Key, err)
	}
	if !seesAnswerProject(read.writer.callerProject, project, private) {
		return errorf(apicode.TakeInHeld, "%s stays where it is because an issue not visible to this credential has a holder", read.issue.Key)
	}
	if claimant != nil {
		return takeInClaimRefusal(read.issue.Key, key, *claimant)
	}
	return errorf(apicode.TakeInHeld, "%s stays where it is: %s on %s is held by session %s", read.issue.Key, role, key, session)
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
	seen := seenBy(caller, open, func(child takeInChild) (string, bool) { return child.project, child.private })
	if len(seen) == 0 {
		return errorf(apicode.TakeInChildren, "%s has open descendants not visible to this credential. Send include_children to take them with it.", issue.Key)
	}
	keys := make([]string, len(seen))
	for i, child := range seen {
		keys[i] = child.key
	}
	return errorf(apicode.TakeInChildren, "%s has open descendants: %s. Send include_children to take them with it.", issue.Key, strings.Join(keys, ", "))
}
