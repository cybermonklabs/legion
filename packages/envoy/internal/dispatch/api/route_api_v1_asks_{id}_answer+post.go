package api

import (
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/roleholder"
)

var _ = core.DeclareRoute(core.RouteDecl{
	OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences, store.OwnerJudgesChecks, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph},
	Method:     http.MethodPost,
	Pattern:    "/api/v1/asks/{id}/answer",
	Caller:     core.CallerRule{Kind: core.CallerThePersonForAPI},
	Sight:      core.SightPathForAPI,
	Description: "Answer an ask with selected options and/or text. The answer's ask.answered event reaches whoever asked, each follower of the ask, and each agent and role the text names, recorded on the event as named_targets. A reference inside code names nobody, and an approve-only token's answer names nobody. An Approve of an approval request is 409 SPEC_FORM when a text of a covered document breaks the form of The Spec. " +
		core.ProjectNamesDescription + core.LimitedLinkMentionDescription +
		" Answering an approval ask also requires the approve scope. Answer an open ask or replace your " +
		"answer with expected_answer_at set to its current at. An answered ask without that precondition " +
		"returns 409 ASK_CLOSED. A stale precondition or one sent for an open ask returns 409 " +
		"ASK_ANSWER_CHANGED. A different person gets 403 NOT_ANSWERER. Replacing an approval answer returns " +
		"409 ASK_APPROVAL_REVIEW. A replacement emits ask.answered with previous_answer. A new document " +
		"version moves an open approval request to that version. If expected_edited_at is stale, the route " +
		"returns 409 ASK_EDITED. Read the new request before answering again. The trimmed text supplied with " +
		"Request changes becomes changes_reason on the review and goes to the author. Dispatch keeps the full " +
		"answer on the ask. The form check does not judge a request for changes. " +
		"While an older build still needs answer words on the block, a replacement without " +
		"text clears the old answer attribute. Dispatch omits words and selected labels if they would grow " +
		fmt.Sprintf("the stored Markdown past %d MiB or %s weighted elements. The state, answerer and time remain and ",
			pmdoc.MaxDocumentBytes>>20, core.RouteDescriptionNumbers.Sprintf("%d", pmdoc.MaxDocumentElements)) +
		"do not count toward that check. A single-build fleet stores no answer words on the block. If a block " +
		"returns, settlement can restore its answer. During the mixed-version rollout, settlement tests the " +
		"returned answers in document order. It keeps words and labels only on the ask when adding them to " +
		"the block would exceed a document limit and make the document bigger. The block still states who " +
		"answered and when. Dispatch reads the answer’s party references in text order. named_targets lists " +
		"each session:<id> or role:<token> once and is absent when none qualifies. Unroutable references are " +
		"ignored. The route does not limit the number of named parties or refuse an answer because of them. " +
		"The outbox sends the event to each named session’s topic and forwards role copies to the role " +
		"holder. A session that also asked or follows receives one copy. The outbox records publication in " +
		"published_destinations and retries failed sends with backoff. The outbox can keep a role copy for " +
		fmt.Sprintf("the next session to claim an unheld role. It can keep it for %s at a time, at most %s, ",
			core.CountInWords(core.WholeDurationUnits(roleholder.KeptRoleWindow, time.Hour), "hour"), core.CountInWords(roleholder.MaxRoleKeeps, "time")) +
		"before it stops and says so in a comment on the ask's issue or document. If the role holder is unresponsive, delivery stays pending " +
		"until the holder responds. A replacement answer notifies the parties its new text names. An " +
		"approve-only answer, an approval from the review route, a settlement restore or a carried approval " +
		"does not record named_targets. A token the secrets broker minted for a person's pod acts for its " +
		"person but does not answer or approve for them: it is 403 PERSON_POD_TOKEN and writes nothing.",
	Handler:             askRoute((*askroutes.Routes).Answer),
	GoingExempt:         "an answer records a person's answer to an ask in their name",
	Successor:           core.SuccessorIs(http.MethodPut, "/asks/{id}/state"),
	WriteClass:          core.ScopeProjectForAPI,
	ID:                  &core.IdRoute{Kind: "ask", NotFound: apicode.NotFound},
	HidesRow:            core.MissingRowV1,
	ApproveOnly:         true,
	ApproveState:        "answered",
	ApproveApprovalAsks: true,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: displaymodel.AskMentionResponse{}, Request: askroutes.AnswerAskInput{},
		Refusals: []core.RouteAnswer{{Status: http.StatusConflict, Body: core.SpecFormError{}}},
	},
	DecisionBlockExempt: "refusing a person's answer text would stop the person answering the ask, which the rule exists to keep possible; the text is held to contracts.DispatchEventBodyMax (asks/routes/end.go)",
})
