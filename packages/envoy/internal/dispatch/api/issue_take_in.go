package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type issueTakeInInput struct {
	Parent           json.RawMessage `json:"parent"`
	ExpectedParent   json.RawMessage `json:"expected_parent,omitempty"`
	Tree             string          `json:"tree" required:"true"`
	Session          string          `json:"session" required:"true"`
	Operation        string          `json:"operation" required:"true" format:"uuid"`
	BlockID          string          `json:"block_id"`
	BlockIDs         []string        `json:"block_ids,omitempty" minItems:"1" uniqueItems:"true"`
	Generation       int64           `json:"generation,omitempty" minimum:"1"`
	IncludeChildren  bool            `json:"include_children"`
	Kind             string          `json:"kind,omitempty" enum:"take_in,takeover,subset" default:"take_in"`
	ExpectedRevision *int64          `json:"expected_revision,omitempty" minimum:"0"`
	Acknowledged     []string        `json:"acknowledged,omitempty"`
}

type issueTakeInWrite struct {
	expectedParent   *string
	tree             string
	session          string
	operation        string
	blockID          string
	includeChildren  bool
	kind             string
	expectedRevision int64
	acknowledged     []string
}

func (take issueTakeInWrite) takeover() bool { return take.kind == model.TakeInKindTakeover }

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
		body := v2Body[issueTakeInInput](r)
		if body.Kind != model.TakeInKindSubset && !s.requireIssueV2(w, r, key) {
			return
		}
		project, _ := s.callerProject(r)
		writer := issueWriter{actor: caller.Recorded(), credential: caller.Credential, callerProject: project}
		if !writer.provesProjectDaemon(legionProjectOf(key)) {
			s.writeHandlerError(w, r, takeInDaemonRefusal(key))
			return
		}
		if body.Kind == model.TakeInKindSubset && s.answerRecordedIssueSubset(w, r, body) {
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
	if kind == "" {
		kind = model.TakeInKindTakeIn
	}
	if kind != model.TakeInKindTakeIn && kind != model.TakeInKindTakeover && kind != model.TakeInKindSubset {
		s.writeHandlerError(w, r, errorf(apicode.InvalidIssue, "kind must be take_in, takeover or subset"))
		return
	}
	parent := body.Parent
	if string(parent) == "null" {
		parent = nil
	}
	if strings.TrimSpace(body.Session) == "" || !isWriteID(body.Operation) || (kind == model.TakeInKindTakeIn && len(parent) == 0) {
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
	var revision int64
	if kind == model.TakeInKindTakeover {
		if body.ExpectedRevision == nil || *body.ExpectedRevision < 0 {
			s.writeHandlerError(w, r, errorf(apicode.InvalidIssue, "expected_revision must be a nonnegative management revision for a takeover"))
			return
		}
		revision = *body.ExpectedRevision
	}
	written, err := s.writeIssue(r.Context(), issueWriteCall{
		key: r.PathValue("key"), writer: writer, fields: updateIssueInput{Parent: parent},
		takeIn: &issueTakeInWrite{expectedParent: expected, tree: tree, session: body.Session, operation: body.Operation,
			blockID: body.BlockID, includeChildren: body.IncludeChildren, kind: kind, expectedRevision: revision, acknowledged: body.Acknowledged},
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, issueTakeInAnswer{Issue: written.issue, TakenIn: *written.takenIn, Changed: written.wrote})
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
func (take issueTakeInWrite) decide(ctx context.Context, q queryer, writer issueWriter, issue model.Issue, parent *string, oldChain, descendants, receivingChain []string) (*model.TakeInReceipt, error) {
	if !writer.provesProjectDaemon(issue.Project) {
		return nil, takeInDaemonRefusal(issue.Key)
	}
	parentKept := parent == nil || stringPointersEqual(issue.Parent, parent)
	if take.takeover() && parentKept {
		if err := take.checkReceivingRoot(ctx, q, issue); err != nil {
			return nil, err
		}
	} else {
		if legionProjectOf(*parent) != issue.Project {
			return nil, errorf(apicode.TakeInNotPermitted, "%s cannot join %s: the parent is in another project", issue.Key, *parent)
		}
		scope, err := readIssueTreeScope(ctx, q, childStatusScopeSQL, issue.Key, parent, nil, take.session, false)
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
		if !parentKept {
			if !scope.architect {
				return nil, errorf(apicode.TakeInNotPermitted, "session %s does not hold the current architect role on %s's parent chain in the Legion tree", take.session, *parent)
			}
			if !stringPointersEqual(issue.Parent, take.expectedParent) {
				return nil, errorf(apicode.IssueChanged, "%s's parent changed since the take-in read", issue.Key)
			}
		}
	}
	receipt := &model.TakeInReceipt{Operation: take.operation, Session: take.session, BlockID: take.blockID, Tree: take.tree, Kind: take.kind}
	if parentKept && !take.takeover() {
		return receipt, nil
	}
	var closed bool
	if err := q.QueryRow(ctx, `select status = 'done' from issues where key = $1`, take.tree).Scan(&closed); err != nil {
		return nil, fmt.Errorf("read the status of the receiving Legion tree %s: %w", take.tree, err)
	}
	if closed {
		return nil, errorf(apicode.IssueClosed, "the receiving Legion tree %s is closed", take.tree)
	}
	if take.takeover() {
		revision, err := take.checkRevision(ctx, q, issue.Key)
		if err != nil {
			return nil, err
		}
		receipt.Revision = revision + 1
		for _, receiving := range receivingChain {
			loops := receiving == issue.Key
			if !loops && take.includeChildren && slices.Contains(descendants, receiving) {
				if err := q.QueryRow(ctx, `select status <> 'done' and project_key = $2 from issues where key = $1`,
					receiving, issue.Project).Scan(&loops); err != nil {
					return nil, fmt.Errorf("check the receiving chain through %s: %w", receiving, err)
				}
			}
			if loops {
				return nil, errorf(apicode.ParentCycle, "taking over %s through %s would loop through the receiving authority chain", issue.Key, receiving)
			}
		}
	}
	if issue.Claim != nil {
		return nil, takeInClaimRefusal(issue.Key, issue.Key, issue.Claim.Actor)
	}
	if err := take.refuseHolder(ctx, q, writer.callerProject, issue, descendants, oldChain); err != nil {
		return nil, err
	}
	if !take.includeChildren && len(descendants) > 0 {
		if err := refuseTakeInChildren(ctx, q, writer.callerProject, issue, descendants); err != nil {
			return nil, err
		}
	}
	return receipt, nil
}

func (take issueTakeInWrite) checkReceivingRoot(ctx context.Context, q queryer, issue model.Issue) error {
	var parent *string
	var holds bool
	err := q.QueryRow(ctx, `select i.parent_key, exists (
		select from issue_role_session_holders h where h.issue_key = i.key and h.role = $3 and h.session = $4
		and not exists (select from issue_managers m where m.issue_key = i.key)
	) from issues i where i.key = $1 and i.project_key = $2`,
		take.tree, issue.Project, specWriterArchitectRole, take.session).Scan(&parent, &holds)
	if errors.Is(err, pgx.ErrNoRows) || take.tree == issue.Key {
		return errorf(apicode.TakeInNotPermitted, "%s cannot take over %s: name a receiving Legion root in this project", take.tree, issue.Key)
	}
	if err != nil {
		return fmt.Errorf("read the receiving architect of %s: %w", take.tree, err)
	}
	scope, err := readChildStatusScope(ctx, q, take.tree, parent, nil, "")
	if err != nil {
		return err
	}
	if scope.root != take.tree {
		return errorf(apicode.TakeInNotPermitted, "%s is not the receiving Legion root for %s", take.tree, issue.Key)
	}
	if !holds {
		return errorf(apicode.TakeInNotPermitted, "session %s does not hold the current architect role on receiving root %s", take.session, take.tree)
	}
	return nil
}

func (take issueTakeInWrite) checkRevision(ctx context.Context, q queryer, key string) (int64, error) {
	var revision int64
	if err := q.QueryRow(ctx, `select coalesce((select revision from issue_managers where issue_key = $1), 0)`, key).Scan(&revision); err != nil {
		return 0, fmt.Errorf("read the management revision of %s: %w", key, err)
	}
	if revision != take.expectedRevision {
		return 0, errorf(apicode.IssueChanged, "%s's management revision changed from %d to %d", key, take.expectedRevision, revision)
	}
	return revision, nil
}

func (take issueTakeInWrite) writeManagers(ctx context.Context, tx pgx.Tx, key, project string, newParent *string, descendants []string) ([]string, error) {
	authorityParent := take.tree
	if newParent != nil {
		authorityParent = *newParent
	}
	if !take.includeChildren {
		descendants = nil
	}
	var issues []string
	err := tx.QueryRow(ctx, `
		with managed as (
			insert into issue_managers (issue_key, tree, authority_parent, revision, operation)
			select $1, $2, $3, 1, $4::uuid
			union all
			select i.key, $2, i.parent_key, 1, $4::uuid
			from issues i where i.key = any($5) and i.status <> 'done' and i.project_key = $6
			on conflict (issue_key) do update set tree = excluded.tree, authority_parent = excluded.authority_parent,
				revision = issue_managers.revision + 1, operation = excluded.operation
			returning issue_key
		)
		select array_agg(issue_key order by issue_key collate "C") from managed
	`, key, take.tree, authorityParent, take.operation, descendants, project).Scan(&issues)
	if err != nil {
		return nil, fmt.Errorf("record takeover of %s: %w", key, err)
	}
	return issues, nil
}

func takeInClaimRefusal(issue, key string, claimant model.Actor) error {
	return errorf(apicode.TakeInHeld, "%s stays where it is: %s holds the Dispatch claim on %s", issue, claimHolder(claimant, ""), key)
}

func (take issueTakeInWrite) refuseHolder(ctx context.Context, q queryer, caller string, issue model.Issue, descendants, ancestors []string) error {
	var key, role, session, project string
	var claimant *model.Actor
	var private bool
	err := q.QueryRow(ctx, `
		select h.issue_key, h.role, h.session, h.claimed_by, h.project_key, p.visibility = 'private'
		from (
			select h.issue_key, h.role, h.session, null::jsonb as claimed_by, i.project_key
			from issue_role_session_holders h
			join issues i on i.key = h.issue_key
			where (h.issue_key = $1
			   or (h.issue_key = any($2) and i.status <> 'done' and (not $5::boolean or i.project_key = $7))
			   or (h.issue_key = any($3) and h.role = $4))
			  and (not $5::boolean or (h.role = $4 and not h.session = any(coalesce($6::text[], '{}'))))
			union all
			select i.key, '', '', i.claimed_by, i.project_key
			from issues i
			where i.key = any($2) and i.status <> 'done' and i.claimed_by is not null
			  and (not $5::boolean or i.project_key = $7)
		) h
		join projects p on p.key = h.project_key
		order by h.claimed_by is null, h.issue_key, h.role, h.session
		limit 1
	`, issue.Key, descendants, ancestors, specWriterArchitectRole, take.takeover(), take.acknowledged, issue.Project).
		Scan(&key, &role, &session, &claimant, &project, &private)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the take-in holders of %s: %w", issue.Key, err)
	}
	if !seesAnswerProject(caller, project, private) {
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
