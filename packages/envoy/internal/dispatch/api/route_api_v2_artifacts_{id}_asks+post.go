package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"net/http"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/asks", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Open a question ask on a project document, a " +
			"bearer naming its session in actor: at most 8 options with unique labels, urgency low, med (the default), high " +
			"or blocking. asked_of names a signed-in person's email; otherwise the project default receives the ask. " +
			core.LimitedAssigneeDescription + core.LimitedLinkMentionDescription +
			"comparison names the comparison that the session started for this question " +
			"(POST /api/v2/artifacts/{id}/ask-comparisons), or with force the refusal that the ask goes past, and unread says that its result " +
			"could not be read; none of the three refuses the ask, and the answer's comparison {id, outcome, reason?, refusal_unknown?} is " +
			"how the ask left the record of it. " +
			"Answers 201 the ask as GET /api/v2/asks/{id} reads it, with advice beside it. After the write " +
			"commits, a related-item check searches the document's project for the question and waits at most 5 seconds; " +
			"the advice's suggestions say whether it found related items (outcome, with the reason in missing when not " +
			"made), how it searched, and the three items most like it with each ask item's answer state. 400 INVALID_ASK or " +
			"ASK_KIND_INPUT for a question it refuses, 400 CAP_EXCEEDED past a bound, 400 ARTIFACT_LINKED for an issue's " +
			"document, 400 ARTIFACT_AGENT_OWNED for a conversation's file, 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&server{Server: s}).openDocumentAskV2,
		Resource: "asks", Kind: core.KindCollectionForAPI, Key: "{id}",
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: askroutes.CreateAskInput{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: askroutes.CreatedAskV2{}, Advice: displaymodel.WriteAdvice{},
			OtherAdvice: []any{displaymodel.SuggestionsOnlyAdvice{}}, Refusals: core.AnchorRefusalAnswers(),
		},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathArtifactForAPI,
		Replay:   core.ReplayKeptOrRecovered(s, (&server{Server: s}).replayDocumentAskV2),
		IDs:      core.V2DocumentIDs(),
		Refusals: core.AskOpenRefusals(core.ProjectDocumentRefusals()...),
	}
})
