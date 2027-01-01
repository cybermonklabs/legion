package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
)

const answerRowText = "Each item is one act of one giver: {id, kind, outcome, actor, by_person, carried, created_at, selected, text, " +
	"ask_id, ask, parent_issue_key, artifacts}. kind is person, plan_review or parent_owner, and outcome answered, declined, " +
	"approved or changes_requested. by_person is true where a person gave it, also through their token. carried is true for an " +
	"approval that Dispatch carried to a later version. ask is the ask as it is now, left out where there is none, and its " +
	"current says that it still holds this answer. artifacts names each artifact that the act recorded a review of: {id, " +
	"review_id, name, slug, project, ref, version, carries_version, content_sha256, content_sha256_source, reason, stands}. " +
	"carries_version is the version that the person approved where the review was carried, and null on every other review. " +
	"stands is true for the review that decides now whether the artifact is approved, with any open request left aside. "

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/answers", Versions: core.OnlyV2ForAPI,
		Description: "List what was decided, by one of ask=<id>, artifact=<id> and issue=<key>. " +
			"ask lists the answer of the question, those that it replaced, and its decline. artifact lists each review of that " +
			"artifact, newest first in the order their events committed, and the item names any other artifact of the same act " +
			"that the caller may read and that is not deleted. issue lists what its questions and its artifacts list, each act once. " +
			"These lists go by created_at, newest first, then by id as text, in descending order. " + answerRowText +
			"{items, total}: the first limit items, 0 to 200 (default 50), and the count of all. " +
			"404 ASK_NOT_FOUND, ARTIFACT_NOT_FOUND or ISSUE_NOT_FOUND.",
		Resource: "answers", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query: answersV2Query{},
		List:  answerList,
		Shape: core.RouteShape{Status: http.StatusOK, Response: GivenAnswers{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.LimitRefusal,
			core.AskMissingRefusal, core.DocumentMissingRefusal, documentkit.IssueMissingRefusal},
		RefusalForm: core.RefusalProblem,
		By:          core.CaseBySent("ask", "artifact", "issue"),
		Cases: core.Cases{
			"ask":      {Entry: answersOfEntry("/asks/{id}/answers", (&Server{Server: s}).listAskAnswersV2, askIDs(), core.AskMissingRefusal), Path: map[string]string{"id": "ask"}},
			"artifact": {Entry: answersOfEntry("/artifacts/{id}/answers", (&Server{Server: s}).listArtifactAnswersV2, documentkit.V2DocumentIDs(), core.DocumentMissingRefusal), Path: map[string]string{"id": "artifact"}},
			"issue":    {Entry: answersOfEntry("/issues/{key}/answers", (&Server{Server: s}).listIssueAnswersV2, nil, documentkit.IssueMissingRefusal), Path: map[string]string{"key": "issue"}},
		},
	}
})

func askIDs() *core.IdRoute { return &core.IdRoute{Kind: "ask", NotFound: apicode.AskNotFound} }

func answersOfEntry(pattern string, handler http.HandlerFunc, ids *core.IdRoute, missing apicode.Refusal) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: pattern, Caller: core.CallerRule{Kind: core.CallerSignedInForAPI},
		Sight:    core.SightPathForAPI,
		Read:     core.ReadNoHistory,
		Handler:  handler,
		Resource: "answers", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query:       answersOfV2Query{},
		List:        answerList,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: GivenAnswers{}},
		IDs:         ids,
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, core.LimitRefusal, missing},
		RefusalForm: core.RefusalProblem,
	}
}
