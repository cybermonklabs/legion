package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const answerRowText = "Each item is one act of one giver: {id, type, kind, outcome, actor, by_person, carried, created_at, selected, text, " +
	"ask_id, ask, parent_issue_key, artifacts}. type is answer where a person answered a question, also where they approved through a " +
	"request, decline where they declined one, and review for a review without an answer: one of their own, a parent's approval, and " +
	"an approval that Dispatch carried. Replies are at GET /comments. created_at of an answer or a review is the time of the " +
	"transaction that recorded it, and that of a decline is its ask's resolution.at, to the microsecond. kind is person, plan_review or parent_owner, and outcome answered, declined, " +
	"approved or changes_requested. by_person is true where a person gave it, also through their token. carried is true for an " +
	"approval that Dispatch carried to a later version. ask is the ask as it is now, left out where there is none, and its " +
	"current says that it still holds this answer. artifacts names each artifact that the act recorded a review of: {id, " +
	"review_id, event_seq, name, slug, project, ref, version, carries_version, content_sha256, content_sha256_source, reason, stands}. " +
	"event_seq is the number of the review's event, the seq that the events of the artifact's issue show, or those of an artifact " +
	"without an issue, and null for a review that is older than the numbers. " +
	"carries_version is the version that the person approved where the review was carried, and null on every other review. " +
	"stands is true for the review that decides now whether the artifact is approved, with any open request left aside. "

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/answers", Versions: routing.OnlyV2,
		Description: "List what was decided, by one of ask=<id>, artifact=<id> and issue=<key>, or with none of them by the caller. " +
			"ask lists the answer of the question, those that it replaced, and its decline. artifact lists each review of that " +
			"artifact, newest first in the order their events committed, and the item names any other artifact of the same act " +
			"that the caller may read and that is not deleted. issue lists what its questions and its artifacts list, each act once. " +
			"Without them the list holds the caller's own answers, declines and reviews, the approvals of theirs that Dispatch " +
			"carried, and the approvals that a parent's architect gave on issues assigned to the caller, and needs the person scope. " +
			"These lists go by created_at, newest first, then by id as text, in descending order. " + answerRowText +
			"An item of the caller's own list carries project and root where it stands on an issue, root being the topmost issue " +
			"above it before the first one that the caller may not read, and through_token where the person's agent gave it: " +
			"its session, the token's name and its scopes. That list alone takes the filters. type is repeatable and keeps the items of any named " +
			"type, and the count of them; a value other than the three is 400. " + ownhistory.V2FiltersDescription +
			"A blank project, root or token_name, and from after to, are 400 INVALID_INPUT. A through_token that is neither true nor false " +
			"and a malformed or repeated bound are 400." +
			" {items, total}: the first limit items, 0 to 200 (default 50), and the count of all. " +
			"404 ASK_NOT_FOUND, ARTIFACT_NOT_FOUND or ISSUE_NOT_FOUND.",
		Resource: "answers", Kind: routing.KindCollection, Key: "{id}",
		Query: answersV2Query{},
		List:  answerList,
		Shape: core.RouteShape{Status: http.StatusOK, Response: GivenAnswers{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.LimitRefusal, core.ValueInvalidRefusal,
			core.AskMissingRefusal, core.DocumentMissingRefusal, documentkit.IssueMissingRefusal},
		RefusalForm: routing.RefusalProblem,
		By:          core.CaseChoice{Sent: []string{"ask", "artifact", "issue"}, None: "mine"},
		Cases: core.Cases{
			"mine":     {Entry: myAnswersEntry(s)},
			"ask":      {Entry: answersOfEntry("/asks/{id}/answers", (&Server{Server: s}).listAskAnswersV2, askIDs(), core.AskMissingRefusal), Path: map[string]string{"id": "ask"}},
			"artifact": {Entry: answersOfEntry("/artifacts/{id}/answers", (&Server{Server: s}).listArtifactAnswersV2, documentkit.V2DocumentIDs(), core.DocumentMissingRefusal), Path: map[string]string{"id": "artifact"}},
			"issue":    {Entry: answersOfEntry("/issues/{key}/answers", (&Server{Server: s}).listIssueAnswersV2, nil, documentkit.IssueMissingRefusal), Path: map[string]string{"key": "issue"}},
		},
	}
})

func askIDs() *routing.IDRoute { return &routing.IDRoute{Kind: "ask", NotFound: apicode.AskNotFound} }

func answersOfEntry(pattern string, handler http.HandlerFunc, ids *routing.IDRoute, missing apicode.Refusal) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: pattern, Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightPath,
		Read:     core.ReadNoHistory,
		Handler:  handler,
		Resource: "answers", Kind: routing.KindCollection, Key: "{id}",
		Query:       answersOfV2Query{},
		List:        answerList,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: GivenAnswers{}},
		IDs:         ids,
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, core.LimitRefusal, missing},
		RefusalForm: routing.RefusalProblem,
	}
}

func myAnswersEntry(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/answers-given", Caller: routing.Caller{Kind: routing.CallerPerson},
		Sight:      routing.SightOpenOnly,
		OwnerRules: []ownerrule.Rule{store.OwnerReadsOwnAnswerTokenScopes},
		Read:       core.ReadNoHistory,
		Handler:    (&Server{Server: s}).listMyDecisionsV2,
		Resource:   "answers", Kind: routing.KindCollection,
		Query:       myAnswersV2Query{},
		List:        answerList,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: GivenAnswers{}},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, core.LimitRefusal, core.ValueInvalidRefusal},
		RefusalForm: routing.RefusalProblem,
	}
}
