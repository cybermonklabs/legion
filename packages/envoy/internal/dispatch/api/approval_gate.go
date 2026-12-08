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

// gateStoredSteps is the project's stored list without the retired `decisions` step, as every
// read of a stored list reads it (gatedStepsWithout): a list of that step alone is [spec].
// kept for one release: check-narrowings
const gateStoredSteps = `case when p.gated_steps = array['` + retiredDecisionsStep + `']::text[] then array['` + model.GatedStepSpec + `']::text[] ` +
	`else array_remove(p.gated_steps, '` + retiredDecisionsStep + `') end`

// issueGateSteps is that list for a root and no steps for a child.
const issueGateSteps = `case when ` + gateRoot + ` then ` + gateStoredSteps + ` else '{}'::text[] end`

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

// gateArtifactsCTEs is the two terms every gate read selects from, over the issues whose keys the
// text[] expression keys names: each issue with its stored steps (gate_issues), and the artifacts
// those steps select (gate_artifacts), resolved with the issue read's role predicates. The batch
// statements read them over $1 (gateArtifactsTerms); the one read, GET /api/v1/me/inbox, over its
// own page's issues, as terms of its one statement (meInboxGateReads).
func gateArtifactsCTEs(keys string) string {
	return `gate_issues as (
		select i.key, ` + issueGateSteps + ` as steps
		from issues i join projects p on p.key = i.project_key where i.key = any(` + keys + `)
	), gate_artifacts as (
		select i.key, a.id, a.kind, a.is_primary, ` + aliasedVerificationRole + ` as is_verification
		from gate_issues i join artifacts a on a.issue_key = i.key
		where (a.is_primary and (cardinality(i.steps) = 0 or '` + model.GatedStepSpec + `' = any(i.steps)))
		   or (` + aliasedVerificationRole + ` and '` + model.GatedStepCriteria + `' = any(i.steps))
	)`
}

// gateArtifactsTerms resolves only the artifacts selected by the stored steps, using the
// issue read's role predicates. All three statements in the batch take the same issue keys:
// pgx needs their arguments before it reads any result. All three read artifact_retirements
// through the shared role predicate (aliasedVerificationRole, documentRolePredicate); the last
// statement (gateVersionsStatement) adds the version probe, and the retired value it returns
// beside the latest version number.
var gateArtifactsTerms = `
	with ` + gateArtifactsCTEs(`$1::text[]`) + `
`

const gateDocumentTextIDs = `array(select id::text from gate_artifacts where kind = 'doc')`

// gateReviewsSelect reads each selected document's latest review from the gate's terms. The
// lateral stops at the first entry in each document's range of the ReviewOrder index.
var gateReviewsSelect = `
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

var gateReviewsStatement = gateArtifactsTerms + gateReviewsSelect

// gateOpenAsksSelect reads each selected document's open approval request from the gate's terms.
var gateOpenAsksSelect = openApprovalAsksFor(gateDocumentTextIDs)

var gateOpenAsksStatement = gateArtifactsTerms + gateOpenAsksSelect
var gateOpenAsksAtCutStatement = gateArtifactsTerms + openApprovalAsksAtCutFor(gateDocumentTextIDs)

// gateVersionsSelect reads each selected document's latest version number and whether it is
// retired, the two facts applyApprovals takes beside the reviews and requests, one row for each
// issue and document (addGateVersion). The retirement is read as docs.ArtifactColumns reads it for
// an artifact read (model.Artifact.Retired).
const gateVersionsSelect = `
	select i.key, i.steps, d.id::text, coalesce(d.is_primary, false), coalesce(d.is_verification, false),
	       case when d.kind = 'doc' then greatest(0,
	           (select max(v.number) from artifact_versions v where v.artifact_id = d.id)) end,
	       exists (select 1 from artifact_retirements r where r.artifact_id = d.id)
	from gate_issues i left join gate_artifacts d on d.key = i.key
`

var gateVersionsStatement = gateArtifactsTerms + gateVersionsSelect

// gateInput is one issue's gate as gateVersionsSelect's rows read it: the issue's steps and its
// documents, each with its approval.
type gateInput struct {
	steps     []string
	documents approvalGateDocuments
}

// addGateVersion reads one row of gateVersionsSelect into inputs, the document's approval by the
// state rule over facts (applyApprovals).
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

// fillGates puts each issue's gate of inputs into gates (approvalGate).
func fillGates(gates map[string][]model.ApprovalGateLine, inputs map[string]*gateInput) {
	for key, input := range inputs {
		gates[key] = approvalGate(input.steps, input.documents)
	}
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
	facts := queueApprovalFacts(ctx, b, keys, gateReviewsStatement, gateOpenAsksStatement, gateOpenAsksAtCutStatement)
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
	b.Queue(gateVersionsStatement, keys).Query(collect)
	return gates
}

func approvalGateAtTheCut(ctx context.Context, gate []model.ApprovalGateLine, place string) {
	at := elementsOf(place + "/approval_gate")
	for index, line := range gate {
		approvalAtTheCut(ctx, line.Approval, at(index))
	}
}
