package api

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// gateRoot uses the same project prefix as legionProjectOf. A parent in another project
// does not put the issue under that project's gate or remove it from its own.
const gateRoot = `(i.parent_key is null or split_part(i.parent_key, '-', 1) <> i.project_key)`

// issueGateSteps is the project's stored list for a root and no steps for a child.
const issueGateSteps = `case when ` + gateRoot + ` then p.gated_steps else '{}'::text[] end`

// issueGatedStepsStatement reads the steps in the first issue-detail batch. At a cut,
// unqualified projects and issues resolve to their shadows.
const issueGatedStepsStatement = `
	select ` + issueGateSteps + ` from issues i join projects p on p.key = i.project_key where i.key = $1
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
	primary, verification, decisions model.ApprovalGateLine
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
		case model.GatedStepDecisions:
			lines[index] = documents.decisions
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
	if len(steps) == 0 {
		return approvalGate(steps, approvalGateDocuments{primary: line(issue.PrimaryArtifactID)})
	}
	return approvalGate(steps, approvalGateDocuments{
		primary: line(issue.PrimaryArtifactID), verification: line(issue.VerificationArtifactID), decisions: line(issue.DecisionsArtifactID),
	})
}

// gateArtifactsTerms resolves only the artifacts selected by the stored steps, using the
// issue read's role predicates. All three statements in the batch take the same issue keys:
// pgx needs their arguments before it reads any result. The version probe appears only in the
// last statement, not in either lookup of review or request ids.
var gateArtifactsTerms = `
	with gate_issues as (
		select i.key, ` + issueGateSteps + ` as steps
		from issues i join projects p on p.key = i.project_key where i.key = any($1::text[])
	), gate_artifacts as (
		select i.key, a.id, a.kind, a.is_primary,
		       ` + aliasedVerificationRole + ` as is_verification, ` + aliasedDecisionsRole + ` as is_decisions
		from gate_issues i join artifacts a on a.issue_key = i.key
		where (a.is_primary and (cardinality(i.steps) = 0 or '` + model.GatedStepSpec + `' = any(i.steps)))
		   or (` + aliasedVerificationRole + ` and '` + model.GatedStepCriteria + `' = any(i.steps))
		   or (` + aliasedDecisionsRole + ` and '` + model.GatedStepDecisions + `' = any(i.steps))
	)
`

const gateDocumentTextIDs = `array(select id::text from gate_artifacts where kind = 'doc')`

// The lateral stops at the first entry in each document's range of the ReviewOrder index.
var gateReviewsStatement = gateArtifactsTerms + `
	select latest.*
	from gate_artifacts d
	cross join lateral (
		select ` + docs.ReviewColumns + `
		from artifact_reviews
		where artifact_id = d.id
		order by ` + docs.ReviewOrder + `
		limit 1
	) latest
	where d.kind = 'doc'
`

var gateOpenAsksStatement = gateArtifactsTerms + openApprovalAsksFor(gateDocumentTextIDs)
var gateOpenAsksAtCutStatement = gateArtifactsTerms + openApprovalAsksAtCutFor(gateDocumentTextIDs)

var gateVersionsStatement = gateArtifactsTerms + `
	select i.key, i.steps, d.id::text, coalesce(d.is_primary, false),
	       coalesce(d.is_verification, false), coalesce(d.is_decisions, false),
	       case when d.kind = 'doc' then greatest(0,
	           (select max(v.number) from artifact_versions v where v.artifact_id = d.id)) end
	from gate_issues i left join gate_artifacts d on d.key = i.key
`

// queueApprovalGates fills gates for the issues on the answered page. The batch's last
// callback uses the review and request facts read by its first two statements.
func queueApprovalGates(ctx context.Context, b *pgx.Batch, keys []string) map[string][]model.ApprovalGateLine {
	if len(keys) == 0 {
		return nil
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	gates := make(map[string][]model.ApprovalGateLine, len(keys))
	facts := queueApprovalFacts(ctx, b, keys, gateReviewsStatement, gateOpenAsksStatement, gateOpenAsksAtCutStatement)
	collect := func(rows pgx.Rows) error {
		type gateInput struct {
			steps     []string
			documents approvalGateDocuments
		}
		inputs := make(map[string]*gateInput, len(keys))
		for rows.Next() {
			var key string
			var steps []string
			var id *string
			var primary, verification, decisions bool
			var latest *int
			if err := rows.Scan(&key, &steps, &id, &primary, &verification, &decisions, &latest); err != nil {
				return err
			}
			input := inputs[key]
			if input == nil {
				input = &gateInput{steps: steps}
				inputs[key] = input
			}
			line := model.ApprovalGateLine{ArtifactID: id}
			if latest != nil {
				line.Approval = applyApprovals(*id, *latest, facts)
			}
			if primary {
				input.documents.primary = line
			}
			if verification {
				input.documents.verification = line
			}
			if decisions {
				input.documents.decisions = line
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for key, input := range inputs {
			gates[key] = approvalGate(input.steps, input.documents)
		}
		return nil
	}
	b.Queue(gateVersionsStatement, keys).Query(collect)
	return gates
}

func approvalGateAtTheCut(ctx context.Context, gate []model.ApprovalGateLine, place string) {
	at := elementsOf(place + "/approval_gate")
	for index, line := range gate {
		approvalAtTheCut(ctx, line.Approval, at(index))
	}
}
