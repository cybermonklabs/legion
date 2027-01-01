package asks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/asks/{id}", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Change an open ask: reword it, " +
			"its author or a credential holding the person scope (another session's ask is 403 NOT_AUTHOR otherwise), a " +
			"block ask's `:::ask` block rewritten with it; or hand it to another person asked_of, the email of somebody " +
			"who has signed in (400 ASSIGNEE_NOT_ALLOWED otherwise), which needs the person scope: the ask waits on them " +
			"from now on, wherever its issue goes, and naming the assignee of its own issue empties the field instead, so the " +
			"ask follows its issue again; either way the row records who handed it on and when (asked_of_by, asked_of_at). " +
			issuekit.LimitedAssigneeDescription +
			"A body naming both, or neither, is 400 INVALID_ASK. A bearer names its session in actor on a reword; a hand-on " +
			"is the person's act, recorded as the person the credential acts for, and a token the secrets broker minted " +
			"for a person's pod, which acts for its person but is not the person, is refused it, 403 PERSON_POD_TOKEN. " +
			"Answers the ask as GET /api/v2/asks/{id} reads it, with the words_revision of its words. words_revision in " +
			"the body of a reword names the revision of the words it was made over, as " +
			"GET /api/v2/issues/{key}/tree?view=conversation or the last reword answered it: where the ask has another " +
			"one now, the reword is 409 NODE_CHANGED with the ask's address in node and its words_revision now in " +
			"current_words_revision, and nothing is written. Without it the reword is written over whatever the ask " +
			"holds. A hand-on changes no words, so one that names words_revision is 400 INVALID_ASK. " +
			"An ask that is not open is 409 ASK_NOT_OPEN, an approval " +
			"request's wording 409 ASK_KIND_FIXED, an ask on a closed issue 409 ISSUE_CLOSED. 404 ASK_NOT_FOUND for an " +
			"id no ask has and, before every rule over what the stored ask holds, for an ask the caller may not read: " +
			"one of a project it does not read, or of an agent's conversation that the conversation's rule does not " +
			"let it read. " + askDryRunText + "In a dry run of a reword, delete_count and words_revision are " +
			"not checked, since the write checks them as it writes; without pictures, the uploads alone are the ask's " +
			"pictures from now on, each with the address its upload to the ask's issue or project would get. A block " +
			"ask refuses ref, pictures and uploads.",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			(&Server{Server: s}).AskRoutes().EditV2(w, r, core.V2Body[askroutes.EditAskV2Input](r), core.V2Query[askroutes.AskWriteQuery](r))
		},
		Resource: "asks", Kind: core.KindItemForAPI, Key: "{id}",
		Query: askroutes.AskWriteQuery{},
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: askroutes.EditAskV2Input{}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: displaymodel.AskEditV2{},
			Refusals: []core.RouteAnswer{{Status: http.StatusConflict, Body: core.WordsChangedBody{}}},
			Also:     []core.RouteAnswer{askDryRunAnswer},
		},
		Authorities: append(routing.AnyoneChanges("question", "options", "multiple", "urgency", "delete_count", "words_revision", "authored_question", "ref", "pictures", "uploads"), askAskedOfAuthority),
		Scope:       core.ScopeProjectForAPI, ProjectOf: core.ProjectPathAskForAPI, HidesRow: missingAskV2,
		WritesContent: true,
		IDs:           v2AskIDs(),
		KeyedFor:      askDryRunKey,
		Refusals: askDryRunRefusals(core.DocumentWriteRefusals(
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.AskMissingRefusal, core.NotAuthorRefusal, core.AssigneeNotSignedInRefusal, core.ValuePastBoundRefusal,
			core.IssueClosedRefusal, core.DocumentDeletedRefusal, askBlockMissingRefusal, core.DocumentPastSizeBoundRefusal, core.AskInvalidRefusal,
			core.EarlierPageRefusedRefusal, core.DeletedSinceReadRefusal, core.DeleteCountNotReadRefusal, core.WordsChangedRefusal,
			apicode.Refusal{Condition: apicode.AskNotOpenToEdit, Code: apicode.AskNotOpen},
			apicode.Refusal{Condition: apicode.AskKindChange, Code: apicode.AskKindFixed},
			apicode.Refusal{Condition: apicode.AskBlockUnrepresentable, Code: apicode.AskBlockText},
			apicode.Refusal{Condition: apicode.PersonPodDecision, Code: apicode.PersonPodToken},
		)),
	}
})
