package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func queueTypedApprovalGates(ctx context.Context, b *store.Batch, keys []string) func() (map[string][]displaymodel.ApprovalGateLine, error) {
	if len(keys) == 0 {
		return func() (map[string][]displaymodel.ApprovalGateLine, error) { return nil, nil }
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	_, atCut := asof.CutFrom(ctx)
	details := inboxstore.QueueGateDetails(b, keys, atCut)
	return func() (map[string][]displaymodel.ApprovalGateLine, error) {
		facts := approvalFacts{reviews: map[string]model.ArtifactReview{}, requests: map[string]openApprovalRequest{}}
		for _, row := range details.Reviews {
			review := model.ArtifactReview{ID: row.ID, ArtifactID: row.ArtifactID, Version: row.Version,
				State: row.State, Kind: row.Kind, CarriesVersion: row.CarriesVersion, Reason: row.Reason, AskID: row.AskID,
				CreatedAt: row.CreatedAt, EventSeq: row.EventSeq, ContentSHA256: row.ContentSHA256,
				ContentSHA256Source: row.ContentSHA256Source, ParentIssueKey: row.ParentIssueKey}
			if err := json.Unmarshal(row.Actor, &review.Actor); err != nil {
				return nil, fmt.Errorf("decode review actor: %w", err)
			}
			facts.reviews[review.ArtifactID] = review
		}
		for _, row := range details.Requests {
			var actor model.Actor
			if err := json.Unmarshal(row.Author, &actor); err != nil {
				return nil, fmt.Errorf("decode approval ask author: %w", err)
			}
			request := openApprovalRequest{id: row.ID, author: actor, waitingOn: row.WaitingOn, documentsUnknown: row.Documents == nil}
			var documents []model.AskApprovalDocument
			if row.Documents != nil {
				if err := json.Unmarshal(row.Documents, &documents); err != nil {
					return nil, fmt.Errorf("decode approval ask documents: %w", err)
				}
			}
			if len(documents) > 1 {
				request.documents = documents
			}
			facts.requests[row.ArtifactID] = request
		}
		gates := make(map[string][]displaymodel.ApprovalGateLine, len(keys))
		inputs := make(map[string]*gateInput, len(keys))
		for _, row := range details.Versions {
			input := inputs[row.Key]
			if input == nil {
				input = &gateInput{steps: row.Steps}
				inputs[row.Key] = input
			}
			line := displaymodel.ApprovalGateLine{ArtifactID: row.ArtifactID}
			if row.Latest != nil {
				line.Approval = artifactApprovalWithTree(applyApprovals(*row.ArtifactID, *row.Latest, row.Retired, facts))
			}
			if row.Primary {
				input.documents.primary = line
			}
			if row.Verification {
				input.documents.verification = line
			}
		}
		fillGates(gates, inputs)
		return gates, nil
	}
}

func collectApprovalGates(gates map[string][]displaymodel.ApprovalGateLine, facts approvalFacts, keys int) func(pgx.Rows) error {
	return func(rows pgx.Rows) error {
		inputs := make(map[string]*gateInput, keys)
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
}

func queueApprovalGates(ctx context.Context, b *pgx.Batch, keys []string) map[string][]displaymodel.ApprovalGateLine {
	if len(keys) == 0 {
		return nil
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	gates := make(map[string][]displaymodel.ApprovalGateLine, len(keys))
	facts := queueApprovalFacts(ctx, b, keys, inboxsql.GateReviews, inboxsql.GateOpenAsks, inboxsql.GateOpenAsksAtCut)
	b.Queue(inboxsql.GateVersions, keys).Query(collectApprovalGates(gates, facts, len(keys)))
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
