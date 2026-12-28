package api

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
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

type approvalGateDocuments struct {
	primary, verification displaymodel.ApprovalGateLine
}

func approvalGate(steps []string, documents approvalGateDocuments) []displaymodel.ApprovalGateLine {
	if len(steps) == 0 {
		return []displaymodel.ApprovalGateLine{documents.primary}
	}
	lines := make([]displaymodel.ApprovalGateLine, len(steps))
	for index, step := range steps {
		switch step {
		case model.GatedStepCriteria:
			lines[index] = documents.verification
		case model.GatedStepSpec:
			lines[index] = documents.primary
		}
		lines[index].Step = step
	}
	return lines
}

func issueApprovalGate(ctx context.Context, issue model.Issue, steps []string, artifacts []model.Artifact) []displaymodel.ApprovalGateLine {
	line := func(id string) displaymodel.ApprovalGateLine {
		for index := range artifacts {
			if artifacts[index].ID == id {
				return displaymodel.ApprovalGateLine{ArtifactID: &artifacts[index].ID,
					Approval: artifactApprovalWithTree(visibleArtifactApproval(ctx, artifacts[index].Project, artifacts[index].Approval))}
			}
		}
		return displaymodel.ApprovalGateLine{}
	}
	documents := approvalGateDocuments{primary: line(issue.PrimaryArtifactID)}
	if len(steps) != 0 {
		documents.verification = line(issue.VerificationArtifactID)
	}
	return approvalGate(steps, documents)
}

func queueApprovalGates(ctx context.Context, b *pgx.Batch, keys []string) map[string][]displaymodel.ApprovalGateLine {
	if len(keys) == 0 {
		return nil
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	gates := make(map[string][]displaymodel.ApprovalGateLine, len(keys))
	facts := queueApprovalFacts(ctx, b, keys, inboxsql.GateReviews, inboxsql.GateOpenAsks, inboxsql.GateOpenAsksAtCut)
	collect := func(rows pgx.Rows) error {
		inputs := make(map[string]*gateInput, len(keys))
		for rows.Next() {
			if err := addGateVersion(rows, facts, inputs); err != nil {
				return err
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		fillGates(gates, inputs)
		projectApprovalGates(ctx, gates)
		return nil
	}
	b.Queue(inboxsql.GateVersions, keys).Query(collect)
	return gates
}

type gateInput struct {
	steps     []string
	documents approvalGateDocuments
}

func addGateVersion(row pgx.Row, facts approvalFacts, inputs map[string]*gateInput) error {
	var key string
	var steps []string
	var id *string
	var primary, verification, retired bool
	var latest *int
	if err := row.Scan(&key, &steps, &id, &primary, &verification, &latest, &retired); err != nil {
		return err
	}
	input := inputs[key]
	if input == nil {
		input = &gateInput{steps: steps}
		inputs[key] = input
	}
	line := displaymodel.ApprovalGateLine{ArtifactID: id}
	if latest != nil {
		line.Approval = artifactApprovalWithTree(applyApprovals(*id, *latest, retired, facts))
	}
	if primary {
		input.documents.primary = line
	}
	if verification {
		input.documents.verification = line
	}
	return nil
}

func fillGates(gates map[string][]displaymodel.ApprovalGateLine, inputs map[string]*gateInput) {
	for key, input := range inputs {
		gates[key] = approvalGate(input.steps, input.documents)
	}
}

func projectApprovalGates(ctx context.Context, gates map[string][]displaymodel.ApprovalGateLine) {
	if !viewerHidesRows(ctx) {
		return
	}
	for issue, lines := range gates {
		source, _ := contracts.IssueProject(issue)
		for i := range lines {
			if lines[i].Approval == nil {
				continue
			}
			stored := &lines[i].Approval.ArtifactApproval
			if projected := visibleArtifactApproval(ctx, source, stored); projected != stored {
				approval := *lines[i].Approval
				approval.ArtifactApproval = *projected
				lines[i].Approval = &approval
			}
		}
	}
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
