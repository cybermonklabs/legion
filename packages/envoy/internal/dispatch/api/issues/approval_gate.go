package issues

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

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

// VisibleApprovalGate returns the approval gate of an issue read with ApprovalGate and its artifacts.
// Each approval names the people and sessions that the document's own row names to the caller.
func (read IssueRead) VisibleApprovalGate(ctx context.Context) []displaymodel.ApprovalGateLine {
	artifacts := make([]model.Artifact, len(read.Artifacts))
	for index, artifact := range read.Artifacts {
		artifacts[index] = core.VisibleArtifactAttribution(ctx, artifact)
	}
	return issueApprovalGate(read.Issue, read.gatedSteps, artifacts)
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
