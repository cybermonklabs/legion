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
)

func (s *server) claimIssueSubset(ctx context.Context, key, tree string, writer issueWriter, body issueTakeInInput) (issueTakeInAnswer, error) {
	if len(body.Parent) != 0 && string(body.Parent) != "null" {
		return issueTakeInAnswer{}, errorf(apicode.InvalidIssue, "parent must be omitted or null for kind subset")
	}
	if body.Generation < 1 {
		return issueTakeInAnswer{}, errorf(apicode.InvalidIssue, "generation must be an integer of at least 1 for kind subset")
	}
	blocks := body.BlockIDs
	slices.Sort(blocks)
	if len(blocks) == 0 {
		return issueTakeInAnswer{}, errorf(apicode.InvalidIssue, "block_ids is required for kind subset: name at least one task block")
	}
	for i, block := range blocks {
		if strings.TrimSpace(block) == "" || (i > 0 && block == blocks[i-1]) {
			return issueTakeInAnswer{}, errorf(apicode.InvalidIssue, "block_ids must contain distinct, nonempty task block IDs")
		}
	}
	project := legionProjectOf(key)
	if !writer.provesProjectDaemon(project) {
		return issueTakeInAnswer{}, takeInDaemonRefusal(key)
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return issueTakeInAnswer{}, err
	}
	defer tx.Rollback(ctx)
	// A reparent or takeover could otherwise change the composition or authority chain during the claim.
	if err := lockIssueDependencyWrite(ctx, tx, project, writer.callerProject, issueWaitsInput{}, ""); err != nil {
		return issueTakeInAnswer{}, err
	}
	if answer, found, err := s.readRecordedIssueSubset(ctx, tx, key, body); found || err != nil {
		return answer, err
	}
	var candidates, owners []string
	if err := tx.QueryRow(ctx, subsetClaimOwnersSQL, key, tree, body.Session, specWriterArchitectRole, project).Scan(&candidates, &owners); err != nil {
		return issueTakeInAnswer{}, fmt.Errorf("find the subset claim's issue owners: %w", err)
	}
	var source subsetClaimSource
	if err := lockIssueOwnersAndRead(ctx, tx, key, owners, `select project_key, status, parent_key,
		coalesce((select tree from issue_managers where issue_key = $1), '') from issues where key = $1 for no key update`,
		&source.project, &source.status, &source.parent, &source.manager); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return issueTakeInAnswer{}, errorf(apicode.IssueNotFound, "no issue %s", key)
		}
		return issueTakeInAnswer{}, err
	}
	if !writer.provesProjectDaemon(source.project) {
		return issueTakeInAnswer{}, takeInDaemonRefusal(key)
	}
	operation := strings.ToLower(body.Operation)
	if err := checkSubsetClaim(ctx, tx, key, source, tree, body.Session, candidates); err != nil {
		return issueTakeInAnswer{}, err
	}
	var heldBlock, heldTree, heldOperation string
	err = tx.QueryRow(ctx, `select block_id, tree, operation::text from task_reservations
		where issue_key = $1 and block_id = any($2::text[]) and generation = $3 order by block_id collate "C" limit 1`,
		key, blocks, body.Generation).
		Scan(&heldBlock, &heldTree, &heldOperation)
	if err == nil {
		return issueTakeInAnswer{}, errorf(apicode.TakeInHeld, "%s's block %s is reserved by tree %s under operation %s", key, heldBlock, heldTree, heldOperation)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return issueTakeInAnswer{}, fmt.Errorf("check task reservations on %s: %w", key, err)
	}
	issue, err := s.loadIssue(ctx, tx, key)
	if err != nil {
		return issueTakeInAnswer{}, err
	}
	receipt := model.TakeInReceipt{Operation: operation, Kind: model.TakeInKindSubset, Tree: tree,
		Session: body.Session, BlockIDs: blocks, Generation: body.Generation}
	if _, err := tx.Exec(ctx, `
		with claim as (
			insert into task_reservation_operations (operation, issue_key, generation, tree, session, block_ids)
			values ($1, $2, $3, $4, $5, $6)
			returning operation, issue_key, generation, tree, session, block_ids
		)
		insert into task_reservations (issue_key, block_id, generation, operation, tree, session)
		select claim.issue_key, block_id, claim.generation, claim.operation, claim.tree, claim.session
		from claim cross join lateral unnest(claim.block_ids) as blocks(block_id)`,
		operation, key, body.Generation, tree, body.Session, blocks); err != nil {
		return issueTakeInAnswer{}, fmt.Errorf("reserve task blocks on %s: %w", key, err)
	}
	answer := issueTakeInAnswer{Issue: issue, TakenIn: receipt, Changed: true}
	if err := bindRequestKeyRecovery(ctx, tx, answer); err != nil {
		return issueTakeInAnswer{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return issueTakeInAnswer{}, err
	}
	return answer, nil
}

func (s *server) readRecordedIssueSubset(ctx context.Context, q queryer, key string, body issueTakeInInput) (issueTakeInAnswer, bool, error) {
	receipt := model.TakeInReceipt{Operation: strings.ToLower(body.Operation), Kind: model.TakeInKindSubset}
	var source string
	err := q.QueryRow(ctx, `select issue_key, tree, session, generation, block_ids
		from task_reservation_operations where operation = $1`, receipt.Operation).
		Scan(&source, &receipt.Tree, &receipt.Session, &receipt.Generation, &receipt.BlockIDs)
	if errors.Is(err, pgx.ErrNoRows) {
		return issueTakeInAnswer{}, false, nil
	}
	if err != nil {
		return issueTakeInAnswer{}, false, fmt.Errorf("read subset operation %s: %w", receipt.Operation, err)
	}
	if len(body.Parent) != 0 && string(body.Parent) != "null" {
		return issueTakeInAnswer{}, false, errorf(apicode.InvalidIssue, "parent must be omitted or null for kind subset")
	}
	slices.Sort(body.BlockIDs)
	if source != key || receipt.Tree != strings.TrimSpace(body.Tree) || receipt.Session != body.Session ||
		receipt.Generation != body.Generation || !slices.Equal(receipt.BlockIDs, body.BlockIDs) {
		return issueTakeInAnswer{}, false, errorf(apicode.TakeInOperationReused, "operation %s already names a different subset claim", receipt.Operation)
	}
	issue, err := s.loadIssue(ctx, q, key)
	return issueTakeInAnswer{Issue: issue, TakenIn: receipt}, true, err
}

func (s *server) answerRecordedIssueSubset(w http.ResponseWriter, r *http.Request, body issueTakeInInput) bool {
	if !isWriteID(body.Operation) {
		return false
	}
	answer, found, err := s.readRecordedIssueSubset(r.Context(), s.deps.Store.Pool, r.PathValue("key"), body)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	if found {
		WriteJSON(w, http.StatusOK, answer)
	}
	return found
}

func (s *server) refuseIssueTakeInKey(w http.ResponseWriter, r *http.Request, err error, _ json.RawMessage) {
	// An operation may have committed between the route's replay check and the key lookup.
	var refused *apiError
	if errors.As(err, &refused) && refused.code == apicode.KeyReused {
		if parsed, ok := decodedV2(r); ok && parsed.bodyRead {
			writer, identityErr := s.requestWriter(r, nil)
			if body := v2Body[issueTakeInInput](r); body.Kind == model.TakeInKindSubset && identityErr == nil &&
				writer.provesProjectDaemon(legionProjectOf(r.PathValue("key"))) && s.answerRecordedIssueSubset(w, r, body) {
				return
			}
		}
	}
	s.writeAuthenticationError(w, r, err)
}

type subsetClaimSource struct {
	project, status, manager string
	parent                   *string
}

var subsetClaimOwnersSQL = `with candidates as (
	select h.issue_key from issue_role_session_holders h join issues i on i.key = h.issue_key
	where h.session = $3 and h.role = $4 and i.project_key = $5
), subjects(key) as (select issue_key from candidates union select $1 union select $2)
select array(select issue_key from candidates), array(
	select distinct a.key from subjects s
	cross join lateral unnest(` + refs.IssueAuthorityAncestorsTerm("s.key", "$5") + `) a(key)
)`

func checkSubsetClaim(ctx context.Context, q queryer, key string, source subsetClaimSource, tree, session string, candidates []string) error {
	if source.status == "done" {
		return errorf(apicode.IssueClosed, "%s is closed", key)
	}
	var rootParent *string
	var rootStatus string
	err := q.QueryRow(ctx, `select parent_key, status from issues where key = $1 and project_key = $2`, tree, source.project).
		Scan(&rootParent, &rootStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return errorf(apicode.TakeInNotPermitted, "%s is not a receiving Legion root in %s", tree, source.project)
	}
	if err != nil {
		return fmt.Errorf("read the receiving Legion root %s: %w", tree, err)
	}
	rootScope, err := readChildStatusScope(ctx, q, tree, rootParent, nil, "")
	if err != nil {
		return err
	}
	if rootScope.root != tree {
		return errorf(apicode.TakeInNotPermitted, "%s is not a receiving Legion root in %s", tree, source.project)
	}
	if rootStatus == "done" {
		return errorf(apicode.IssueClosed, "the receiving Legion tree %s is closed", tree)
	}
	architect, err := subsetClaimArchitect(ctx, q, tree, session, candidates)
	if err != nil {
		return err
	}
	if !architect {
		return errorf(apicode.TakeInNotPermitted, "session %s does not hold the current architect role on an issue in Legion tree %s", session, tree)
	}
	manager := source.manager
	if manager == "" {
		sourceScope, err := readChildStatusScope(ctx, q, key, source.parent, nil, "")
		if err != nil {
			return err
		}
		manager = sourceScope.root
	}
	if manager == tree {
		return errorf(apicode.TakeInNotPermitted, "Legion tree %s already manages %s", tree, key)
	}
	var sameComposition bool
	if err := q.QueryRow(ctx, subsetCompositionSQL, key, tree, source.project).Scan(&sameComposition); err != nil {
		return fmt.Errorf("compare the compositions of %s and %s: %w", key, tree, err)
	}
	if !sameComposition {
		return errorf(apicode.TakeInNotPermitted, "%s is outside the composition of Legion tree %s", key, tree)
	}
	return nil
}

func subsetClaimArchitect(ctx context.Context, q queryer, tree, session string, candidates []string) (bool, error) {
	for _, key := range candidates {
		var parent *string
		err := q.QueryRow(ctx, `select i.parent_key from issues i
			join issue_role_session_holders h on h.issue_key = i.key
			where i.key = $1 and h.session = $2 and h.role = $3
			and not exists (select from issue_managers m where m.issue_key = i.key)`, key, session, specWriterArchitectRole).Scan(&parent)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("read the architect of %s: %w", key, err)
		}
		scope, err := readChildStatusScope(ctx, q, key, parent, nil, "")
		if err != nil || scope.root == tree {
			return scope.root == tree, err
		}
	}
	return false, nil
}

var subsetCompositionSQL = `select ` + refs.IssueCompositionRootTerm("$1", "$3") + ` = ` + refs.IssueCompositionRootTerm("$2", "$3")
