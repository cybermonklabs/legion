package documents

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) supersededApprovalAdvice(
	ctx context.Context,
	tx pgx.Tx,
	ledger *docs.Ledger,
	route string,
	issueKey string,
	artifactID string,
	version int,
) *displaymodel.SupersededApproval {
	if review, queued := ledger.PendingReview(artifactID); queued {
		return supersededBy(&review, version)
	}
	stored, held := ledger.StoredReview(artifactID)
	approval := supersededBy(stored, version)
	if held && approval == nil {
		return nil
	}
	var gates []displaymodel.SupersededApprovalGate
	readErr, lostErr := documentkit.ReadOnSavepoint(ctx, tx, documentkit.ReadUnderBound(ctx, documentkit.Of(s.Server).BoundAdvice(), func(adviceTx pgx.Tx) error {
		var err error
		if !held {
			if approval, err = newestReviewAsApproval(ctx, adviceTx, artifactID, version); err != nil || approval == nil {
				return err
			}
		}
		gates, err = supersededApprovalGates(ctx, adviceTx, artifactID)
		return err
	}))
	if err := errors.Join(readErr, lostErr); err != nil {
		documentkit.Of(s.Server).LogAdviceError(route, issueKey, "superseded_approval", err)
	}
	if lostErr != nil || approval == nil {
		return nil
	}
	if readErr == nil {
		approval.DesignGates = gates
	}
	return approval
}

func supersededApprovalGates(ctx context.Context, q store.Queryer, artifactID string) ([]displaymodel.SupersededApprovalGate, error) {
	rows, err := q.Query(ctx, `
		select g.issue, g.step
		from design_gates g
		join issues i on i.key = g.issue
		join projects p on p.key = i.project_key
		where g.artifact_id = $1 and i.status <> 'done'
		  and g.step = any($2::text[]) -- kept for one release: design-gate-rows
		  and coalesce(g.holds, g.step = any(p.gated_steps) or (g.step = $3 and p.gated_steps = array[$4]::text[])) -- kept for one release: check-narrowings
		order by g.issue, array_position($2::text[], g.step)
	`, artifactID, model.GatedStepsKnown,
		// kept for one release: check-narrowings
		model.GatedStepSpec, inboxsql.RetiredDecisionsStep)
	if err != nil {
		return nil, fmt.Errorf("read the design gates this document records: %w", err)
	}
	defer rows.Close()
	seen := core.IssueKeySeen(ctx)
	var gates []displaymodel.SupersededApprovalGate
	for rows.Next() {
		var gate displaymodel.SupersededApprovalGate
		if err := rows.Scan(&gate.Issue, &gate.Step); err != nil {
			return nil, err
		}
		if seen(gate.Issue) {
			gates = append(gates, gate)
		}
	}
	return gates, rows.Err()
}

func newestReviewAsApproval(ctx context.Context, q store.Queryer, artifactID string, version int) (*displaymodel.SupersededApproval, error) {
	review, err := docs.NewestReview(ctx, q, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the document's newest review: %w", err)
	}
	return supersededBy(review, version), nil
}

func supersededBy(review *model.ArtifactReview, version int) *displaymodel.SupersededApproval {
	if review == nil || review.State != "approved" || review.Version != version-1 {
		return nil
	}
	return &displaymodel.SupersededApproval{
		ApprovedVersion: review.Version,
		CarriesVersion:  review.CarriesVersion,
		Version:         version,
		ApprovedBy:      review.Actor.ID,
	}
}

func (s *Server) movedApprovalRequestAdvice(
	ctx context.Context,
	tx pgx.Tx,
	ledger *docs.Ledger,
	route string,
	issueKey string,
	artifactID string,
) *displaymodel.MovedApprovalRequest {
	if ledger.Asks.Approval(artifactID) == nil && ledger.Asks.Requestless(artifactID) {
		return nil
	}
	var moved *displaymodel.MovedApprovalRequest
	readErr, lostErr := documentkit.ReadOnSavepoint(ctx, tx, documentkit.ReadUnderBound(ctx, documentkit.Of(s.Server).BoundAdvice(), func(adviceTx pgx.Tx) error {
		var err error
		moved, err = readMovedApprovalRequest(ctx, adviceTx, ledger, artifactID)
		return err
	}))
	if err := errors.Join(readErr, lostErr); err != nil {
		documentkit.Of(s.Server).LogAdviceError(route, issueKey, "moved_approval_request", err)
		return nil
	}
	return moved
}

func readMovedApprovalRequest(ctx context.Context, q pgx.Tx, ledger *docs.Ledger, artifactID string) (*displaymodel.MovedApprovalRequest, error) {
	ask := ledger.Asks.Approval(artifactID)
	if ask == nil {
		var err error
		if ask, err = asks.OpenRequestUnchecked(ctx, q, artifactID); err != nil || ask == nil {
			return nil, err
		}
	}
	if ask.State != "open" || ask.Approval == nil {
		return nil, nil
	}
	if !asks.AwaitsHandBack(ask.Approval.Documents) {
		return nil, nil
	}
	rows, err := movedApprovalArtifacts(ctx, q, ask.Approval.Documents)
	if err != nil {
		return nil, err
	}
	moved := &displaymodel.MovedApprovalRequest{
		AskID:     ask.ID,
		Documents: make([]displaymodel.MovedApprovalDocument, 0, len(ask.Approval.Documents)),
	}
	if lead, ok := rows[ask.Approval.Documents[0].ArtifactID]; ok {
		if lead.IssueKey != nil {
			moved.Issue = *lead.IssueKey
		} else {
			moved.Project = lead.Project
		}
	}
	for _, document := range ask.Approval.Documents {
		entry := displaymodel.MovedApprovalDocument{
			ArtifactID:       document.ArtifactID,
			Name:             document.Name,
			RequestedVersion: document.RequestedVersion,
			Version:          document.Version,
		}
		if artifact, ok := rows[document.ArtifactID]; ok {
			entry.Name = artifact.Name
			entry.Primary = artifact.Primary
			entry.Role = documentkit.DocumentRoleOf(artifact)
		}
		moved.Documents = append(moved.Documents, entry)
	}
	return moved, nil
}

func movedApprovalArtifacts(
	ctx context.Context,
	q store.Queryer,
	documents []model.AskApprovalDocument,
) (map[string]model.Artifact, error) {
	ids := make([]string, len(documents))
	for index, document := range documents {
		ids[index] = document.ArtifactID
	}
	rows, err := q.Query(ctx, `
		select `+docs.ArtifactColumns+`
		from artifacts`+docs.ArtifactDeletionJoin+` where id::text = any($1::text[])
	`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the documents an approval request names: %w", err)
	}
	artifacts, err := documentkit.CollectArtifacts(rows)
	if err != nil {
		return nil, fmt.Errorf("read the documents an approval request names: %w", err)
	}
	byID := make(map[string]model.Artifact, len(artifacts))
	for _, artifact := range artifacts {
		byID[artifact.ID] = artifact
	}
	return byID, nil
}

type DocumentWriteAdvice struct {
	*displaymodel.DocumentBlocks
	*displaymodel.EditBlocks
	SupersededApproval   *displaymodel.SupersededApproval   `json:"superseded_approval,omitempty"`
	MovedApprovalRequest *displaymodel.MovedApprovalRequest `json:"moved_approval_request,omitempty"`
	PlanSize             *displaymodel.PlanSize             `json:"plan_size,omitempty" description:"The estimated tokens of each plan_task block of the issue's plan document as written, and one proposed cut of its tasks in two. A task's estimate is the byte length of its whole block over 3.75, rounded. Present only after a write that stored a version of an issue's plan document that holds a plan_task block. The numbers change nothing: the write, its status and every gate stand as they would without them."`
}
