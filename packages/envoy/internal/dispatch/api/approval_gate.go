package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const issueGatedStepsStatement = `
	select ` + inboxsql.IssueGateSteps + ` from issues i join projects p on p.key = i.project_key where i.key = $1
`

func scanIssueGatedSteps(rows pgx.Rows) ([]string, error) {
	var steps []string
	for rows.Next() {
		if err := rows.Scan(&steps); err != nil {
			return nil, err
		}
	}
	return steps, rows.Err()
}

func issueApprovalGate(issue model.Issue, steps []string, artifacts []model.Artifact) []displaymodel.ApprovalGateLine {
	line := func(id string) displaymodel.ApprovalGateLine {
		for index := range artifacts {
			if artifacts[index].ID == id {
				return displaymodel.ApprovalGateLine{ArtifactID: &artifacts[index].ID, Approval: core.ArtifactApprovalWithTree(artifacts[index].Approval)}
			}
		}
		return displaymodel.ApprovalGateLine{}
	}
	documents := core.ApprovalGateDocuments{Primary: line(issue.PrimaryArtifactID)}
	if len(steps) != 0 {
		documents.Verification = line(issue.VerificationArtifactID)
	}
	return core.ApprovalGate(steps, documents)
}

type workflowApprovalBasis struct {
	Required bool                    `json:"required" required:"true"`
	Approved bool                    `json:"approved" required:"true"`
	Cited    []workflowApprovalInput `json:"cited" nullable:"false" required:"true"`
	Revision int64                   `json:"revision" required:"true"`
}

type workflowApprovalInput struct {
	ArtifactID string `json:"artifact_id" required:"true"`
	Name       string `json:"name" required:"true"`
	Version    int    `json:"version" required:"true"`
	Approved   bool   `json:"approved" required:"true"`
}

func readWorkflowApproval(ctx context.Context, tx pgx.Tx, issue string) (workflowApprovalBasis, error) {
	basis := workflowApprovalBasis{Approved: true, Cited: []workflowApprovalInput{}}
	batch := &pgx.Batch{}
	gates := core.QueueApprovalGates(ctx, batch, []string{issue})
	batch.Queue(`select i.last_seq::bigint + p.last_seq from issues i join projects p on p.key = i.project_key where i.key = $1`, issue).
		QueryRow(func(row pgx.Row) error { return row.Scan(&basis.Revision) })
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return workflowApprovalBasis{}, err
	}
	lines := gates[issue]
	var ids []string
	for _, line := range lines {
		if line.Step == "" {
			continue
		}
		basis.Required = true
		if line.ArtifactID != nil && line.Approval != nil && line.Approval.LatestVersion > 0 {
			ids = append(ids, *line.ArtifactID)
		}
	}
	if !basis.Required {
		return basis, nil
	}
	live, err := readWorkflowApprovalDocuments(ctx, tx, ids)
	if err != nil {
		return workflowApprovalBasis{}, err
	}
	for _, line := range lines {
		if line.Step == "" {
			continue
		}
		id := core.Deref(line.ArtifactID)
		name, found := live[id]
		if !found {
			basis.Approved = false
			continue
		}
		approved := line.Approval.State == "approved"
		basis.Approved = basis.Approved && approved
		basis.Cited = append(basis.Cited, workflowApprovalInput{
			ArtifactID: id, Name: name, Version: line.Approval.LatestVersion, Approved: approved,
		})
	}
	return basis, nil
}

func readWorkflowApprovalDocuments(ctx context.Context, tx pgx.Tx, ids []string) (map[string]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	query := `select artifacts.id::text, artifacts.name from artifacts` + docs.ArtifactDeletionJoin + `
		where artifacts.id = any(($1::text[])::uuid[]) and artifact_deletions.deleted_at is null
		and not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id)`
	args := []any{ids}
	if core.ViewerHidesRows(ctx) {
		viewer, _ := core.ViewerFrom(ctx)
		query += ` and ` + access.DocumentClause("artifacts", "$2")
		args = append(args, access.VisibilityArgument(viewer))
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	documents := make(map[string]string, len(ids))
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		documents[id] = name
	}
	return documents, rows.Err()
}
