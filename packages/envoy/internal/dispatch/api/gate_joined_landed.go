package api

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (g *GateReader) settleLandedJoinedTask(ctx context.Context, prior *workflowstore.TaskWorkflow, pull *workflowstore.TaskPull, source *workflowstore.TaskAttempt) error {
	s := g.s
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select distinct joined_scopes from workflow_task_carried_heads
		where issue_key = $1 and receipt_id = $2::uuid and repository = lower($3)
		  and pull_request = $4 and base_ref = $5 and head_sha = $6 and joined_scopes is not null and not joined_withdrawn`,
		prior.Issue, source.Report.ID, pull.Repository, pull.Number, pull.Base, pull.Head)
	if err != nil {
		return err
	}
	proofs, err := pgx.CollectRows(rows, pgx.RowTo[[]joinedContentScope])
	if err != nil || len(proofs) == 0 {
		return err
	}
	owner, repo, ok := strings.Cut(pull.Repository, "/")
	if !ok {
		return fmt.Errorf("read the delivered merge: %q is not a repository", pull.Repository)
	}
	token, err := g.contentsToken(ctx, owner, repo, pull.Repository)
	if err != nil {
		return err
	}
	verified := make(map[joinedContentScope]bool)
	for _, proof := range proofs {
		for _, scope := range proof {
			if verified[scope] {
				continue
			}
			preserved, err := s.deps.GitHub.JoinedComponentContentPreserved(ctx, token, owner, repo, scope.Base, scope.Commit, pull.Merge)
			if err != nil || !preserved {
				return err
			}
			verified[scope] = true
		}
	}
	if len(verified) == 0 {
		return nil
	}
	return g.recordLandedTaskCarry(ctx, prior, pull, source)
}

func (g *GateReader) recordLandedTaskCarry(ctx context.Context, prior *workflowstore.TaskWorkflow, pull *workflowstore.TaskPull, source *workflowstore.TaskAttempt) error {
	s := g.s
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwners(ctx, tx, store.IssueOwner(prior.Issue)); err != nil {
		return err
	}
	held, err := workflowstore.ReadTaskWorkflow(ctx, tx, prior.Issue)
	if err != nil {
		return err
	}
	current := held.Pull(pull.Repository, pull.Number)
	work := taskMergeProducer(held, pull.Repository, pull.Number)
	if held.Revision != prior.Revision || !held.Open || !held.Plan.TaskForm() || held.Plan.ID != prior.Plan.ID ||
		held.Plan.Generation != prior.Plan.Generation || planDocument(held.Plan) != planDocument(prior.Plan) ||
		current == nil || !current.Protected || current.Base != pull.Base || current.Head != pull.Head || current.Merge != pull.Merge ||
		work == nil || work.ID != source.ID || !work.PassStands || work.Report.ID != source.Report.ID {
		return errReportStale
	}
	if !current.JoinedDeliveryOwed(work.Report) {
		return tx.Commit(ctx)
	}
	changed, err := tx.Exec(ctx, `
		update workflow_task_carried_heads c set landed_sha = $7
		where c.issue_key = $1 and c.receipt_id = $2::uuid and c.repository = lower($3) and c.pull_request = $4
		  and c.base_ref = $5 and c.head_sha = $6 and c.joined_scopes is not null and not c.joined_withdrawn
		  and c.landed_sha is distinct from $7
		  and exists (select from events where issue_key = $1 and type = $8 and lower(payload->>'repository') = lower($3)
		      and payload @> jsonb_build_object('number', $4::int, 'base', $5::text, 'head', $6::text,
		       'merge', $7::text, 'state', 'merged', 'protected', true))`,
		prior.Issue, source.Report.ID, current.Repository, current.Number, current.Base, current.Head, current.Merge, delivery.FinalizedEventType)
	if err != nil {
		return err
	}
	if changed.RowsAffected() == 0 {
		return errReportStale
	}
	return g.publishTaskCarry(ctx, tx, held, source.Task)
}

func (g *GateReader) withdrawJoinedCarry(ctx context.Context, tx pgx.Tx, held *workflowstore.TaskWorkflow, pull *workflowstore.TaskPull, base string, source *workflowstore.TaskAttempt) error {
	changed, err := tx.Exec(ctx, `
		update workflow_task_carried_heads c set joined_withdrawn = true
		where c.issue_key = $1 and c.repository = lower($2) and c.pull_request = $3
		  and c.base_ref = $4 and c.head_sha = $5 and c.base_sha = $6
		  and not c.joined_withdrawn and c.landed_sha is null
		  and exists (select from workflow_task_carried_heads source
		      where (source.issue_key, source.repository, source.pull_request, source.base_ref, source.head_sha, source.base_sha) =
		            (c.issue_key, c.repository, c.pull_request, c.base_ref, c.head_sha, c.base_sha)
		        and source.receipt_id = $7::uuid and source.joined_scopes is not null)`,
		held.Issue, pull.Repository, pull.Number, pull.Base, pull.Head, base, source.Report.ID)
	if err != nil {
		return err
	}
	if changed.RowsAffected() == 0 {
		return tx.Commit(ctx)
	}
	return g.publishTaskCarry(ctx, tx, held, source.Task)
}
