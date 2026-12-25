package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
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
				return displaymodel.ApprovalGateLine{ArtifactID: &artifacts[index].ID, Approval: artifactApprovalWithTree(artifacts[index].Approval)}
			}
		}
		return displaymodel.ApprovalGateLine{}
	}
	documents := workflowstore.ApprovalGateDocuments{Primary: line(issue.PrimaryArtifactID)}
	if len(steps) != 0 {
		documents.Verification = line(issue.VerificationArtifactID)
	}
	return workflowstore.ApprovalGate(steps, documents)
}

func approvalGateAtTheCut(ctx context.Context, gate []displaymodel.ApprovalGateLine, place string) {
	at := elementsOf(place + "/approval_gate")
	for index, line := range gate {
		if line.Approval != nil {
			approvalAtTheCut(ctx, &line.Approval.ArtifactApproval, at(index))
		}
	}
}

func registerApprovalGateTrees(reader *displayTreeReader, gate []displaymodel.ApprovalGateLine) {
	for _, line := range gate {
		if line.Approval != nil {
			reader.textOf(&line.Approval.ReasonTree, line.Approval.Reason)
		}
	}
}

// readWorkflowApproval is issue's approval basis as the request's reader sees its documents.
func readWorkflowApproval(ctx context.Context, tx pgx.Tx, issue string) (workflowstore.WorkflowApprovalBasis, error) {
	var hidden *model.Viewer
	if viewerHidesRows(ctx) {
		viewer, _ := viewerFrom(ctx)
		hidden = &viewer
	}
	return workflowstore.ReadWorkflowApproval(ctx, tx, issue, hidden)
}
