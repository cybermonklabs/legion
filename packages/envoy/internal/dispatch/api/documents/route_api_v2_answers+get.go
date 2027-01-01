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
		Description: "List what was decided. artifact=<id> lists each review of that artifact, newest first in the order their " +
			"events committed, and the item names any other artifact of the same act that the caller may read and that is not " +
			"deleted. " + answerRowText + "{items, total}: the first limit items, 0 to 200 (default 50), and the count of all. " +
			"404 ARTIFACT_NOT_FOUND.",
		Resource: "answers", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query:       answersV2Query{},
		List:        answerList,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: GivenAnswers{}},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, core.LimitRefusal, core.DocumentMissingRefusal},
		RefusalForm: core.RefusalProblem,
		By:          core.CaseBySent("artifact"),
		Cases: core.Cases{
			"artifact": {Entry: artifactAnswersEntry(s), Path: map[string]string{"id": "artifact"}},
		},
	}
})

func artifactAnswersEntry(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/answers", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI},
		Sight:    core.SightPathForAPI,
		Read:     core.ReadNoHistory,
		Handler:  (&Server{Server: s}).listArtifactAnswersV2,
		Resource: "answers", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query:       artifactAnswersV2Query{},
		List:        answerList,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: GivenAnswers{}},
		IDs:         documentkit.V2DocumentIDs(),
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, core.LimitRefusal, core.DocumentMissingRefusal},
		RefusalForm: core.RefusalProblem,
	}
}
