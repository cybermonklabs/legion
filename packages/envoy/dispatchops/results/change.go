package results

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Change retracts one result, or records which earlier result it replaces.
var Change = routing.Declare(Operations, routing.Operation[ChangeInput, ReadOutput]{
	Huma: huma.Operation{Method: http.MethodPatch, Path: "/results/{id}", Description: "Change what Dispatch says of one stored result of a check. The result itself stays as it was recorded, and stays readable. A request does one of two things.\n\n" +
		"With retracted it retracts the result, and reason says why the result is wrong. " +
		"Three callers may: the session that recorded the result, the session that holds the Dispatch claim of the issue that the result was recorded on, and a person. Every other caller is 403 RETRACTION_FORBIDDEN. " +
		"The same retraction by the same caller answers the result and records nothing, and any other retraction of a retracted result is 409 RESULT_RETRACTED. " +
		"Nothing takes a retraction back, so retracted is true or left out: record a new result instead. It appends result.retracted to the issue that holds the check.\n\n" +
		"With supersedes it records that the result replaces the earlier result of that id, and reason says why the check was measured again, in at least three words and twelve letters or digits. " +
		"earlier_context and later_context name the branch and the environment of each measurement, and the branch is the same one. " +
		"Neither result may be retracted, and both hold the same check, words, subject, program, commit, repository and run branch. The earlier one was stored first. " +
		"Dispatch reads from GitHub that the branch has the commit. " +
		"A signed-in person or a credential that proves its session may send it, and not the one that recorded the later result: every other caller is 403 RESULT_SUPERSESSION_FORBIDDEN. " +
		"Where a result was recorded before Dispatch stored run branches, a signed-in person attests to the branch with attest_legacy_branches. " +
		"The same explanation by the same caller answers the result and records nothing, and a second one is 409 RESULT_SUPERSESSION_CONFLICT. It appends result.superseded to the issue that holds the check.\n\n" +
		"Both at once, and neither of them, are 400 INVALID_INPUT. The answer is the result as GET /api/v2/results/{id} gives it. " +
		"404 RESULT_NOT_FOUND is the answer for an id that no result has, and for a result whose check or whose recording issue the caller does not see."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, OwnerRules: []ownerrule.Rule{store.OwnerJudgesChecks}, ProjectOf: routing.ProjectPathResult, IDs: &routing.IDRoute{Reason: "a check result id"},
		HidesRow: Missing, Scope: routing.ScopeProject,
		Resource: "results", Kind: routing.KindItem, Key: "{id}",
		Refusals: []apicode.Refusal{
			{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.ResultMissing, Code: apicode.ResultNotFound},
			{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope},
			{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull},
			{Condition: apicode.ResultRetractedBefore, Code: apicode.ResultRetracted},
			{Condition: apicode.RetractionByOther, Code: apicode.RetractionForbidden},
			{Condition: apicode.RetractionReasonBlank, Code: apicode.RetractionInput},
			{Condition: apicode.ResultSupersessionInvalid, Code: apicode.ResultSupersessionInput},
			{Condition: apicode.ResultSupersessionReviewer, Code: apicode.ResultSupersessionForbidden},
			{Condition: apicode.ResultSupersessionAlreadySet, Code: apicode.ResultSupersessionConflict},
			{Condition: apicode.GitHubReadFailed, Code: apicode.GitHubUnreadable},
		},
	},
})

// Missing is the refusal of an id that no result has.
func Missing(string) error { return apicode.Refuse(apicode.ResultNotFound, "result not found") }

// ChangeInput is what a request to change a result names.
type ChangeInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body ChangeBody
}

// ChangeBody is one of two changes: Retracted, or Supersedes with the contexts of both measurements.
type ChangeBody struct {
	Retracted            *bool                                 `json:"retracted" doc:"true retracts the result. It goes with reason alone."`
	Supersedes           *string                               `json:"supersedes" doc:"The id of the earlier result that this one replaces. It goes with reason, earlier_context and later_context."`
	Reason               string                                `json:"reason" required:"true" doc:"Why the result is wrong, or why the check was measured again."`
	EarlierContext       *displaymodel.CheckMeasurementContext `json:"earlier_context" doc:"Where the earlier result was measured."`
	LaterContext         *displaymodel.CheckMeasurementContext `json:"later_context" doc:"Where this result was measured."`
	AttestLegacyBranches bool                                  `json:"attest_legacy_branches" doc:"Attests to the run branches of measurements that were recorded before Dispatch stored run branches. Only a signed-in person can."`
	Actor                *model.Actor                          `json:"actor" doc:"The session that writes, for a caller with a bearer token."`
}

// Refusal is why the body names no change, and nil where it names one.
func (body ChangeBody) Refusal() error {
	evidence := body.EarlierContext != nil || body.LaterContext != nil || body.AttestLegacyBranches
	switch {
	case body.Retracted != nil && body.Supersedes != nil:
		return apicode.RefuseInput("retracted", apicode.InvalidInput, "give retracted or supersedes, and not both: each is a change of its own")
	case body.Retracted == nil && body.Supersedes == nil:
		return apicode.Refuse(apicode.InvalidInput, "give retracted with its reason, or supersedes with its reason, earlier_context and later_context")
	case body.Retracted != nil && !*body.Retracted:
		return apicode.RefuseInput("retracted", apicode.InvalidInput, "nothing takes a retraction back, so retracted is true or left out: record a new result for the check")
	case body.Retracted != nil && evidence:
		return apicode.RefuseInput("retracted", apicode.InvalidInput, "earlier_context, later_context and attest_legacy_branches go with supersedes, and not with retracted")
	case body.Supersedes != nil && (body.EarlierContext == nil || body.LaterContext == nil):
		return apicode.RefuseInput("supersedes", apicode.InvalidInput, "supersedes goes with reason, earlier_context and later_context")
	}
	return nil
}
