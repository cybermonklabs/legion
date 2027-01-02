// Package supersessions declares the write that says why one check result replaces an earlier one. Package
// checks of internal/dispatch/api holds the handler (SupersessionOperations) and the statements.
package supersessions

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("supersessions", routing.Policy{})

var Record = routing.Declare(Operations, routing.Operation[RecordInput, RecordAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPut,
		Path:   "/results/{id}/supersession",
		Description: "Explain why the result {id} replaces the earlier result named in supersedes. Use at least three words and " +
			"twelve letters or digits in reason. Give both measurement contexts with the branch recorded with each result " +
			"and each environment. The measurements must be unretracted and match in check, check words, subject, program, " +
			"commit, repository and recorded run branch. The earlier result must have been inserted first. " +
			"A signed-in person or a session proved by its credential can review another author. Newly recorded later results " +
			"need a verified author. Only a signed-in person can review a pre-existing result with no proved recorder. " +
			"If an older measurement has no recorded run branch, an independent signed-in person can explicitly attest " +
			"to it with attest_legacy_branches. Dispatch stores the attestation with that person's identity and the branches " +
			"they provided. Dispatch derives no run branch from the commit. Newly recorded measurements need their own run branch. " +
			"Dispatch resolves the exact branch in the measurement's repository and checks that the branch head carries the commit. " +
			"A project-scoped credential must cover the check and both recording issues. " +
			"Both results stay readable. For branch code checks the link makes the earlier result stop counting at that branch " +
			"while the later result still counts. Recording the explanation appends result.superseded so Legion can refresh " +
			"a waiting close check. An identical request by the same reviewer returns the existing explanation.",
	},
	Policy: routing.Policy{
		Resource:  "supersession",
		Kind:      routing.KindSingleton,
		Caller:    routing.Caller{Kind: routing.CallerResultSupersession},
		Versions:  routing.OnlyV2,
		Sight:     routing.SightPath,
		Scope:     routing.ScopeProject,
		ProjectOf: routing.ProjectPathResult,
		IDs:       &routing.IDRoute{Reason: "a check result id"},
		Refusals: []apicode.Refusal{
			{Condition: apicode.ResultMissing, Code: apicode.ResultNotFound},
			{Condition: apicode.ResultSupersessionInvalid, Code: apicode.ResultSupersessionInput},
			{Condition: apicode.GitHubReadFailed, Code: apicode.GitHubUnreadable},
			{Condition: apicode.ResultSupersessionReviewer, Code: apicode.ResultSupersessionForbidden},
			{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope},
			{Condition: apicode.ResultSupersessionAlreadySet, Code: apicode.ResultSupersessionConflict},
			{Condition: apicode.ResultRetractedBefore, Code: apicode.ResultRetracted},
		},
	},
})

type RecordInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body CheckResultSupersessionInput
}

type CheckResultSupersessionInput struct {
	Actor                *model.Actor                         `json:"actor"`
	Supersedes           string                               `json:"supersedes" required:"true"`
	Reason               string                               `json:"reason" required:"true"`
	EarlierContext       displaymodel.CheckMeasurementContext `json:"earlier_context" required:"true"`
	LaterContext         displaymodel.CheckMeasurementContext `json:"later_context" required:"true"`
	AttestLegacyBranches bool                                 `json:"attest_legacy_branches" description:"Attest to missing run branches of measurements recorded before Dispatch captured run branches. Only a signed-in person can attest."`
}

type RecordAnswer struct {
	Body displaymodel.CheckResultSupersession
}
