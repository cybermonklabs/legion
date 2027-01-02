package asks

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asks/compare"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"net/http"
	"strconv"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/asks", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Open a question ask on a project document, a " +
			"bearer naming its session in actor: at most " + strconv.Itoa(askroutes.MaxOptions) + " options with unique labels, urgency low, med (the default), high " +
			"or blocking. asked_of names a signed-in person's email; otherwise the project default receives the ask. " +
			issuekit.AskedOfDescription + issuekit.LimitedLinkMentionDescription +
			askDryRunDescription +
			"Answers 201 the ask as GET /api/v2/asks/{id} reads it, with advice beside it. After the write " +
			"commits, a related-item check searches the document's project for the question and waits at most 5 seconds; " +
			"the advice's suggestions say whether it found related items (outcome, with the reason in missing when not " +
			"made), how it searched, and the three items most like it with each ask item's answer state. 400 INVALID_ASK or " +
			"ASK_KIND_INPUT for a question it refuses, 400 CAP_EXCEEDED past a bound, 400 ARTIFACT_LINKED for an issue's " +
			"document, 400 ARTIFACT_AGENT_OWNED for a conversation's file, 404 ARTIFACT_NOT_FOUND. " + askCreateDryRunText + "A dry run gives each " +
			"upload the address its upload to the document's project would get.",
		OwnerRules: []store.OwnerRule{store.OwnerWeighsRelatedTerms},
		Recovery:   core.RecoverableWrite[core.AskRecovery]{Write: (&Server{Server: s}).openDocumentAskV2, Replay: (&Server{Server: s}).replayDocumentAskV2, KeepsAnswer: true}.On(s),
		Resource:   "asks", Kind: routing.KindCollection, Key: "{id}",
		Query: askroutes.CreateAskQuery{},
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: askroutes.CreateAskV2Input{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: askroutes.CreatedAskV2{}, Advice: displaymodel.WriteAdvice{},
			OtherAdvice: []any{displaymodel.SuggestionsOnlyAdvice{}}, Refusals: core.AnchorRefusalAnswers(),
			Also: []core.RouteAnswer{{Status: http.StatusOK, Body: compare.Verdict{}}},
		},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathArtifact,
		KeyedFor: askCreateDryRunKey,
		IDs:      documentkit.V2DocumentIDs(),
		Refusals: askDryRunRefusals(AskOpenRefusals(core.ProjectDocumentRefusals()...)),
	}
})
