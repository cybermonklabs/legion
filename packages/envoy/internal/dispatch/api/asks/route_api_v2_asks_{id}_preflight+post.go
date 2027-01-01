package asks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/asks/{id}/preflight", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Check a change of an open ask, and the image uploads planned before it, as the uploads and " +
			"PATCH /api/v2/asks/{id} would check them now. The body is the PATCH's without delete_count and " +
			"words_revision, which the PATCH checks as it writes, plus uploads. pictures names images " +
			"already uploaded. Each upload names the file it will send, which is also its caption, and is one more " +
			"picture after pictures, in order; without pictures, the uploads alone are the ask's pictures. Dispatch " +
			"gives each upload the address its upload to the ask's issue or project would get once the earlier uploads " +
			"are stored, refuses it as the upload would be refused, and checks the question with every picture's line " +
			"against the wording limits. The ask must be open, of a kind whose wording may change, and on an open " +
			"issue; a block ask refuses ref and pictures. A 204 response means the checks passed. The route stores nothing.",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			(&Server{Server: s}).AskRoutes().PreflightEdit(w, r, core.V2Body[askroutes.EditAskPreflightInput](r))
		},
		Resource: "preflight", Kind: core.KindComputationForAPI,
		Body:        core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: askroutes.EditAskPreflightInput{}},
		Shape:       core.RouteShape{Status: http.StatusNoContent},
		Authorities: []core.AuthorityRuleForAPI{askAskedOfAuthority},
		Scope:       core.ScopeProjectForAPI, ProjectOf: core.ProjectPathAskForAPI, HidesRow: missingAskV2,
		IDs:          v2AskIDs(),
		NoRequestKey: true, GoingExempt: core.GoingWriteReadAsPost,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.AskMissingRefusal, core.NotAuthorRefusal, core.AssigneeNotSignedInRefusal, core.ValuePastBoundRefusal,
			core.IssueClosedRefusal, core.DocumentDeletedRefusal, core.AskInvalidRefusal, core.RoleDocumentNameRefusal,
			{Condition: apicode.AskNotOpenToEdit, Code: apicode.AskNotOpen},
			{Condition: apicode.AskKindChange, Code: apicode.AskKindFixed},
			{Condition: apicode.AskBlockUnrepresentable, Code: apicode.AskBlockText},
			{Condition: apicode.PersonPodDecision, Code: apicode.PersonPodToken},
			{Condition: apicode.UploadInvalid, Code: apicode.InvalidArtifact},
			{Condition: apicode.UploadKindMismatch, Code: apicode.ArtifactKindMismatch},
			{Condition: apicode.UploadRetired, Code: apicode.DocumentRetired},
			{Condition: apicode.DecisionsName, Code: apicode.DecisionsAreNodes},
		},
	}
})
