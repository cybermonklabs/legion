package issues

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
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
func (read IssueRead) VisibleApprovalGate(ctx context.Context) []displaymodel.ApprovalGateLine {
	line := func(id string) displaymodel.ApprovalGateLine {
		for _, artifact := range read.Artifacts {
			if artifact.ID == id {
				return core.VisibleGateLine(ctx, artifact.Project, artifact.ID, artifact.Approval)
			}
		}
		return displaymodel.ApprovalGateLine{}
	}
	documents := core.ApprovalGateDocuments{Primary: line(read.Issue.PrimaryArtifactID)}
	if len(read.gatedSteps) != 0 {
		documents.Verification = line(read.Issue.VerificationArtifactID)
	}
	return core.ApprovalGate(read.gatedSteps, documents)
}
