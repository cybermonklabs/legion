package api

import (
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/roleholder"
)

var _ = declareRoute(routeDecl{
	OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences},
	Method:     http.MethodPost, Pattern: "/api/v1/asks/{id}/answer", Auth: authAny,
	Sight: sightPath,
	Description: "Answer an ask with selected options and/or text. The answer's ask.answered event reaches whoever asked, each follower of the ask, and each agent and role the text names, recorded on the event as named_targets. A reference inside code names nobody, and an approve-only token's answer names nobody. An Approve of an approval request is 409 SPEC_FORM when a text of a covered document breaks the form of The Spec. " +
		projectNamesDescription + limitedLinkMentionDescription +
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
			pmdoc.MaxDocumentBytes>>20, routeDescriptionNumbers.Sprintf("%d", pmdoc.MaxDocumentElements)) +
		"do not count toward that check. A single-build fleet stores no answer words on the block. If a block " +
		"returns, settlement can restore its answer. During the mixed-version rollout, settlement tests the " +
		"returned answers in document order. It keeps words and labels only on the ask when adding them to " +
		"the block would exceed a document limit and make the document bigger. The block still states who " +
		"answered and when. Dispatch reads the answer’s party references in text order. named_targets lists " +
		"each session:<id> or role:<token> once and is absent when none qualifies. Unroutable references are " +
		"ignored. The route does not limit the number of named parties. While access is restricted, an answer " +
		"that names a session whose credential may not read the ask is 403 SESSION_OUTSIDE_PROJECT and writes " +
		"nothing. A named session that the caller may not see refuses nothing, as one that does not exist, and " +
		"neither does one whose registration cannot be read, whose copy waits until it can. " +
		"The outbox sends the event to each named session’s topic and forwards role copies to the role " +
		"holder. A session that also asked or follows receives one copy. The outbox records publication in " +
		"published_destinations and retries failed sends with backoff. The outbox can keep a role copy for " +
		fmt.Sprintf("the next session to claim an unheld role. It can keep it for %s at a time, at most %s, ",
			countInWords(wholeDurationUnits(roleholder.KeptRoleWindow, time.Hour), "hour"), countInWords(roleholder.MaxRoleKeeps, "time")) +
		"before recording role.undelivered. If the role holder is unresponsive, delivery stays pending " +
		"until the holder responds. A replacement answer notifies the parties its new text names. An " +
		"approve-only answer, an approval from the review route, a settlement restore or a carried approval " +
		"does not record named_targets. A token the secrets broker minted for a person's pod acts for its " +
		"person but does not answer or approve for them: it is 403 PERSON_POD_TOKEN and writes nothing.",
	Handler:             (*server).answerAsk,
	Successor:           successorIs(http.MethodPut, "/asks/{id}/state"),
	WriteClass:          scopeProject,
	ID:                  &idRoute{Kind: "ask", NotFound: apicode.NotFound},
	OAuthScopes:         routeScopeSet{model.ScopePerson},
	ApproveOnly:         true,
	ApproveState:        "answered",
	ApproveApprovalAsks: true,
	Shape: routeShape{
		Status: http.StatusOK, Response: askMentionResponse{}, Request: answerAskInput{},
		Refusals: []routeAnswer{{Status: http.StatusConflict, Body: specFormError{}}},
	},
})
