package api

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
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

func issueApprovalGate(issue model.Issue, steps []string, artifacts []model.Artifact) []displaymodel.ApprovalGateLine {
	line := func(id string) displaymodel.ApprovalGateLine {
		for index := range artifacts {
			if artifacts[index].ID == id {
				return displaymodel.ApprovalGateLine{ArtifactID: &artifacts[index].ID, Approval: artifactApprovalWithTree(artifacts[index].Approval)}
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
	if keys == nil {
		keys = []string{}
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

func approvalGateAtTheCut(ctx context.Context, gate []displaymodel.ApprovalGateLine, place string) {
	at := asof.ElementsOf(place + "/approval_gate")
	for index, line := range gate {
		if line.Approval != nil {
			approvalAtTheCut(ctx, &line.Approval.ArtifactApproval, at(index))
		}
	}
}

func registerApprovalGateTrees(reader *texttrees.Reader, gate []displaymodel.ApprovalGateLine) {
	for _, line := range gate {
		if line.Approval != nil {
			reader.TextOf(&line.Approval.ReasonTree, line.Approval.Reason)
		}
	}
}
