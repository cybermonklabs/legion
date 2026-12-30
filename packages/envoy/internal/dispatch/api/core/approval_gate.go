package core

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

type ApprovalGateDocuments struct {
	Primary, Verification displaymodel.ApprovalGateLine `json:"-" dispatch:"private"`
}

func ApprovalGate(steps []string, documents ApprovalGateDocuments) []displaymodel.ApprovalGateLine {
	if len(steps) == 0 {
		return []displaymodel.ApprovalGateLine{documents.Primary}
	}
	lines := make([]displaymodel.ApprovalGateLine, len(steps))
	for index, step := range steps {
		switch step {
		case model.GatedStepCriteria:
			lines[index] = documents.Verification
		case model.GatedStepSpec:
			lines[index] = documents.Primary
		}
		lines[index].Step = step
	}
	return lines
}

func QueueApprovalGates(ctx context.Context, b *pgx.Batch, keys []string) map[string][]displaymodel.ApprovalGateLine {
	if keys == nil {
		keys = []string{}
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	gates := make(map[string][]displaymodel.ApprovalGateLine, len(keys))
	facts := queueApprovalFacts(ctx, b, keys, inboxsql.GateReviews, inboxsql.GateOpenAsks, inboxsql.GateOpenAsksAtCut)
	collect := func(rows pgx.Rows) error {
		inputs := make(map[string]*GateInput, len(keys))
		for rows.Next() {
			if err := AddGateVersion(rows, facts, inputs); err != nil {
				return err
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		FillGates(gates, inputs)
		return nil
	}
	b.Queue(inboxsql.GateVersions, keys).Query(collect)
	return gates
}

type GateInput struct {
	steps     []string
	documents ApprovalGateDocuments
}

func AddGateVersion(row pgx.Row, facts ApprovalFacts, inputs map[string]*GateInput) error {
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
		input = &GateInput{steps: steps}
		inputs[key] = input
	}
	line := displaymodel.ApprovalGateLine{ArtifactID: id}
	if latest != nil {
		line.Approval = ArtifactApprovalWithTree(applyApprovals(*id, *latest, retired, facts))
	}
	if primary {
		input.documents.Primary = line
	}
	if verification {
		input.documents.Verification = line
	}
	return nil
}

func FillGates(gates map[string][]displaymodel.ApprovalGateLine, inputs map[string]*GateInput) {
	for key, input := range inputs {
		gates[key] = ApprovalGate(input.steps, input.documents)
	}
}

func ApprovalGateAtTheCut(ctx context.Context, gate []displaymodel.ApprovalGateLine, place string) {
	at := asof.ElementsOf(place + "/approval_gate")
	for index, line := range gate {
		if line.Approval != nil {
			ApprovalAtTheCut(ctx, &line.Approval.ArtifactApproval, at(index))
		}
	}
}

func RegisterApprovalGateTrees(reader *texttrees.Reader, gate []displaymodel.ApprovalGateLine) {
	for _, line := range gate {
		if line.Approval != nil {
			reader.TextOf(&line.Approval.ReasonTree, line.Approval.Reason)
		}
	}
}
