package api

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// issueGatedStepsStatement reads the steps in the first issue-detail batch. At a cut,
// unqualified projects and issues resolve to their shadows.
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
	primary, verification model.ApprovalGateLine
}

// approvalGate builds the same lines for an issue and its Inbox rows. Missing documents
// leave their lines in place; an ungated issue has just its primary document and no step name.
func approvalGate(steps []string, documents approvalGateDocuments) []model.ApprovalGateLine {
	if len(steps) == 0 {
		return []model.ApprovalGateLine{documents.primary}
	}
	lines := make([]model.ApprovalGateLine, len(steps))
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

// issueApprovalGate uses the documents and approvals already loaded by the issue read.
func issueApprovalGate(issue model.Issue, steps []string, artifacts []model.Artifact) []model.ApprovalGateLine {
	line := func(id string) model.ApprovalGateLine {
		for index := range artifacts {
			if artifacts[index].ID == id {
				return model.ApprovalGateLine{ArtifactID: &artifacts[index].ID, Approval: artifacts[index].Approval}
			}
		}
		return model.ApprovalGateLine{}
	}
	documents := approvalGateDocuments{primary: line(issue.PrimaryArtifactID)}
	if len(steps) != 0 {
		documents.verification = line(issue.VerificationArtifactID)
	}
	return approvalGate(steps, documents)
}

// queueApprovalGates fills gates for the issues on the answered page. The batch's last
// callback uses the review and request facts read by its first two statements.
func queueApprovalGates(ctx context.Context, b *pgx.Batch, keys []string) map[string][]model.ApprovalGateLine {
	if len(keys) == 0 {
		return nil
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	gates := make(map[string][]model.ApprovalGateLine, len(keys))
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

// gateInput is what one issue's approval gate is built from: its steps and its gate documents.
type gateInput struct {
	steps     []string
	documents approvalGateDocuments
}

// addGateVersion reads one row of inboxsql.GateVersions into inputs, each document's approval by
// the state rule every gate read applies (applyApprovals) over facts.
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
	line := model.ApprovalGateLine{ArtifactID: id}
	if latest != nil {
		line.Approval = applyApprovals(*id, *latest, retired, facts)
	}
	if primary {
		input.documents.primary = line
	}
	if verification {
		input.documents.verification = line
	}
	return nil
}

// fillGates puts each issue's lines into gates, by approvalGate.
func fillGates(gates map[string][]model.ApprovalGateLine, inputs map[string]*gateInput) {
	for key, input := range inputs {
		gates[key] = approvalGate(input.steps, input.documents)
	}
}

func approvalGateAtTheCut(ctx context.Context, gate []model.ApprovalGateLine, place string) {
	at := elementsOf(place + "/approval_gate")
	for index, line := range gate {
		approvalAtTheCut(ctx, line.Approval, at(index))
	}
}
