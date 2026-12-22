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
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type issueTakeoverInput struct {
	Tree             string          `json:"tree" required:"true"`
	Parent           json.RawMessage `json:"parent,omitempty"`
	Session          string          `json:"session" required:"true"`
	Operation        string          `json:"operation" required:"true" format:"uuid"`
	ExpectedRevision *int64          `json:"expected_revision" required:"true" nullable:"false" minimum:"0"`
	Acknowledged     []string        `json:"acknowledged,omitempty"`
	IncludeChildren  bool            `json:"include_children"`
	BlockID          string          `json:"block_id"`
}

type issueTakeoverWrite struct {
	issueTransferTerms
	expectedRevision int64
	acknowledged     []string
}

type issueTakeoverAnswer struct {
	Issue     model.Issue          `json:"issue" required:"true"`
	TakenOver issueTakeoverReceipt `json:"taken_over" required:"true"`
	Changed   bool                 `json:"changed" required:"true"`
}

type issueTakeoverReceipt struct {
	Operation string   `json:"operation" required:"true" format:"uuid"`
	Session   string   `json:"session" required:"true"`
	BlockID   string   `json:"block_id" required:"true"`
	Tree      string   `json:"tree" required:"true"`
	Kind      string   `json:"kind" required:"true" enum:"takeover"`
	Revision  int64    `json:"revision" required:"true" minimum:"1"`
	Issues    []string `json:"issues" required:"true" nullable:"false" minItems:"1"`
}

func (s *server) takeOverIssue(w http.ResponseWriter, r *http.Request) {
	writer, err := s.requestWriter(r, nil)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	body := v2Body[issueTakeoverInput](r)
	tree := strings.TrimSpace(body.Tree)
	if tree == "" || strings.TrimSpace(body.Session) == "" || !isWriteID(body.Operation) {
		s.writeHandlerError(w, r, errorf(apicode.InvalidIssue, "takeover needs a receiving tree, an architect session and an operation UUID"))
		return
	}
	if body.ExpectedRevision == nil || *body.ExpectedRevision < 0 {
		s.writeHandlerError(w, r, errorf(apicode.InvalidIssue, "expected_revision must be a nonnegative management revision for a takeover"))
		return
	}
	parent := body.Parent
	if string(parent) == "null" {
		parent = nil
	}
	take := issueTakeoverWrite{expectedRevision: *body.ExpectedRevision, acknowledged: body.Acknowledged,
		issueTransferTerms: issueTransferTerms{tree: tree, session: body.Session, operation: body.Operation,
			blockID: body.BlockID, includeChildren: body.IncludeChildren},
	}
	written, err := s.writeIssue(r.Context(), issueWriteCall{
		key: r.PathValue("key"), writer: writer, fields: updateIssueInput{Parent: parent},
		transfer: &issueTransfer{tree: tree, decide: take.decide, lockMoveDefaults: lockTakeoverRepoDefault, recover: queueTakeoverRecovery},
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, takeoverAnswer(written.issue, *written.transferReceipt, written.wrote))
}

func takeoverAnswer(issue model.Issue, receipt model.TakeInReceipt, changed bool) issueTakeoverAnswer {
	return issueTakeoverAnswer{Issue: issue, Changed: changed, TakenOver: issueTakeoverReceipt{
		Operation: receipt.Operation, Session: receipt.Session, BlockID: receipt.BlockID, Tree: receipt.Tree,
		Kind: receipt.Kind, Revision: receipt.Revision, Issues: receipt.Issues,
	}}
}

func queueTakeoverRecovery(ctx context.Context, b *store.WriteBatch, issue model.Issue, receipt model.TakeInReceipt) error {
	return queueRequestKeyRecovery(ctx, b, takeoverAnswer(issue, receipt, true))
}

func (s *server) replayIssueTakeover(w http.ResponseWriter, _ *http.Request, answer issueTakeoverAnswer, _ []byte) {
	WriteJSON(w, http.StatusOK, answer)
}

func lockTakeoverRepoDefault(ctx context.Context, tx pgx.Tx, project string) error {
	// Both sides of the repository comparison can inherit the same project default.
	return store.LockOwner(ctx, tx, store.ProjectOwner(project))
}

func (take issueTakeoverWrite) decide(ctx context.Context, tx pgx.Tx, read issueTransferRead) (issueTransferPlan, error) {
	issue, parent := read.issue, read.parent
	if !read.writer.provesProjectDaemon(issue.Project) {
		return issueTransferPlan{}, takeInDaemonRefusal(issue.Key)
	}
	revision, previous, err := take.readOperation(ctx, tx, issue.Key)
	if err != nil {
		return issueTransferPlan{}, err
	}
	if previous != nil {
		return issueTransferPlan{receipt: previous, unchanged: true}, nil
	}
	if err := read.checkIssue(ctx, tx); err != nil {
		return issueTransferPlan{}, err
	}
	if parent == nil || stringPointersEqual(issue.Parent, parent) {
		parent = nil
		if err := take.checkReceivingRoot(ctx, tx, issue); err != nil {
			return issueTransferPlan{}, err
		}
	} else {
		scope, err := take.receivingParentScope(ctx, tx, issue, *parent)
		if err != nil {
			return issueTransferPlan{}, err
		}
		if !scope.architect {
			return issueTransferPlan{}, receivingArchitectRefusal(take.session, *parent)
		}
	}
	if err := checkReceivingTreeOpen(ctx, tx, take.tree); err != nil {
		return issueTransferPlan{}, err
	}
	if revision != take.expectedRevision {
		return issueTransferPlan{}, errorf(apicode.IssueChanged, "%s's management revision changed from %d to %d", issue.Key, take.expectedRevision, revision)
	}
	for _, receiving := range read.receivingChain {
		loops := receiving == issue.Key
		if !loops && take.includeChildren && slices.Contains(read.descendants, receiving) {
			if err := tx.QueryRow(ctx, `select status <> 'done' and project_key = $2 from issues where key = $1`,
				receiving, issue.Project).Scan(&loops); err != nil {
				return issueTransferPlan{}, fmt.Errorf("check the receiving chain through %s: %w", receiving, err)
			}
		}
		if loops {
			return issueTransferPlan{}, errorf(apicode.ParentCycle, "taking over %s through %s would loop through the receiving authority chain", issue.Key, receiving)
		}
	}
	if issue.Claim != nil {
		return issueTransferPlan{}, takeInClaimRefusal(issue.Key, issue.Key, issue.Claim.Actor)
	}
	if err := take.refuseHolder(ctx, tx, read); err != nil {
		return issueTransferPlan{}, err
	}
	if !take.includeChildren && len(read.descendants) > 0 {
		if err := refuseTakeInChildren(ctx, tx, read.writer.callerProject, issue, read.descendants); err != nil {
			return issueTransferPlan{}, err
		}
	}
	var repo *string
	if parent != nil && issue.Repo == nil && issue.ResolvedRepo != nil {
		receivingRepo, err := refs.IssueRepository(ctx, tx, *parent)
		if err != nil {
			return issueTransferPlan{}, err
		}
		if !stringPointersEqual(issue.ResolvedRepo, receivingRepo) {
			repo = issue.ResolvedRepo
		}
	}
	receipt := take.receipt(model.TakeInKindTakeover)
	receipt.Revision = revision + 1
	return issueTransferPlan{receipt: receipt, repo: repo, write: func(ctx context.Context, tx pgx.Tx) error {
		var err error
		receipt.Issues, err = take.writeManagers(ctx, tx, read, parent)
		return err
	}}, nil
}

func (take issueTakeoverWrite) checkReceivingRoot(ctx context.Context, q queryer, issue model.Issue) error {
	var parent *string
	var holds bool
	err := q.QueryRow(ctx, `select i.parent_key, exists (
		select from issue_role_session_holders h where h.issue_key = i.key and h.role = $3 and h.session = $4
		and not h.session = any(coalesce(m.replaced_sessions, '{}'))
	) from issues i left join issue_managers m on m.issue_key = i.key where i.key = $1 and i.project_key = $2`,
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

func (take issueTakeoverWrite) readOperation(ctx context.Context, q queryer, key string) (int64, *model.TakeInReceipt, error) {
	// The event keeps the original receipt even after a later takeover changes the manager
	// of the selected issue or any of the descendants its receipt names.
	var receipt model.TakeInReceipt
	err := q.QueryRow(ctx, `select e.payload->'taken_in'
		from events e where e.issue_key = $1 and e.type = 'issue.updated'
		and e.payload->'taken_in'->>'kind' = $3
		and lower(e.payload->'taken_in'->>'operation') = $2::uuid::text
		order by e.seq desc limit 1`, key, take.operation, model.TakeInKindTakeover).Scan(&receipt)
	if err == nil {
		return 0, &receipt, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, fmt.Errorf("read the committed takeover receipt of %s for %s: %w", key, take.operation, err)
	}

	var revision int64
	if err := q.QueryRow(ctx, `select coalesce((select revision from issue_managers where issue_key = $1), 0)`, key).Scan(&revision); err != nil {
		return 0, nil, fmt.Errorf("read the management revision of %s: %w", key, err)
	}
	return revision, nil, nil
}

func (take issueTakeoverWrite) writeManagers(ctx context.Context, tx pgx.Tx, read issueTransferRead, newParent *string) ([]string, error) {
	authorityParent := take.tree
	if newParent != nil {
		authorityParent = *newParent
	}
	var descendants []string
	if take.includeChildren {
		descendants = read.descendants
	}
	var issues []string
	err := tx.QueryRow(ctx, `
		with managed as (
			insert into issue_managers (issue_key, tree, authority_parent, revision, operation, replaced_sessions)
			select $1, $2, $3, 1, $4::uuid, coalesce($7::text[], '{}')
			union all
			select i.key, $2, i.parent_key, 1, $4::uuid, coalesce($7::text[], '{}')
			from issues i where i.key = any($5) and i.status <> 'done' and i.project_key = $6
			on conflict (issue_key) do update set tree = excluded.tree, authority_parent = excluded.authority_parent,
				revision = issue_managers.revision + 1, operation = excluded.operation,
				replaced_sessions = array(select unnest(issue_managers.replaced_sessions) union select unnest(excluded.replaced_sessions) order by 1)
			returning issue_key
		)
		select array_agg(issue_key order by issue_key collate "C") from managed
	`, read.issue.Key, take.tree, authorityParent, take.operation, descendants, read.issue.Project, take.acknowledged).Scan(&issues)
	if err != nil {
		return nil, fmt.Errorf("record takeover of %s: %w", read.issue.Key, err)
	}
	return issues, nil
}

func (take issueTakeoverWrite) refuseHolder(ctx context.Context, q queryer, read issueTransferRead) error {
	return refuseTransferHolder(q.QueryRow(ctx, `
		select h.issue_key, h.role, h.session, h.claimed_by, p.key, p.visibility = 'private'
		from (
			select h.issue_key, h.role, h.session, null::jsonb as claimed_by, i.project_key
			from issue_role_session_holders h
			join issues i on i.key = h.issue_key
			left join issue_managers m on m.issue_key = i.key
			where h.role = $4
			  and not h.session = any(coalesce($5::text[], '{}'))
			  and not h.session = any(coalesce(m.replaced_sessions, '{}'))
			  and (h.issue_key = $1 or h.issue_key = any($3)
			    or (h.issue_key = any($2) and i.status <> 'done' and i.project_key = $6))
			union all
			select i.key, '', '', i.claimed_by, i.project_key
			from issues i
			where i.key = any($2) and i.status <> 'done' and i.claimed_by is not null and i.project_key = $6
		) h
		join projects p on p.key = h.project_key
		order by h.claimed_by is null, h.issue_key, h.role, h.session
		limit 1
	`, read.issue.Key, read.descendants, read.oldChain, specWriterArchitectRole, take.acknowledged, read.issue.Project), read)
}
