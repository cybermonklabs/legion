package issues

import (
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/inbox/inboxsql"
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

// ApprovalGate returns the approval gate of an issue read with IssueReadParts.ApprovalGate.
func (read IssueRead) ApprovalGate() []displaymodel.ApprovalGateLine {
	line := func(id string) displaymodel.ApprovalGateLine {
		for index := range read.Artifacts {
			if artifact := &read.Artifacts[index]; artifact.ID == id {
				return displaymodel.ApprovalGateLine{ArtifactID: &artifact.ID, Approval: documentkit.ArtifactApprovalWithTree(artifact.Approval)}
			}
		}
		return displaymodel.ApprovalGateLine{}
	}
	documents := documentkit.ApprovalGateDocuments{Primary: line(read.Issue.PrimaryArtifactID)}
	if len(read.gatedSteps) != 0 {
		documents.Verification = line(read.Issue.VerificationArtifactID)
	}
	return documentkit.ApprovalGate(read.gatedSteps, documents)
}
