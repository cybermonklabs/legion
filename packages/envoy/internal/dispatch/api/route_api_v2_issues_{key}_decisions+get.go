package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/decisions", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  s.DeclaredRead("GET /api/v1/issues/{key}/decisions"),
		Description: "The issue's decisions, read from the store as GET /api/v1/issues/{key}/decisions answers its " +
			"decisions member: each live `decision` block node of any of its documents and each answered ask the issue " +
			"asked, in the order of that read's entries, with its block, ref and text, its text_sha256 (a decision's " +
			"own words, none of the readings it closes with), kind agent for a decision and person for an answered ask " +
			"or a decision a person decided that nobody kept, the asks it came from, its uncertainty, whether it is " +
			"replaced, the version its words last changed in, the keep a person recorded, whether it waits for review, " +
			"and one link per spec node it shaped, each stale when the decision's words changed after the tie and the " +
			"node's text has not changed since. No read answers from the text of a decisions document. limit 1 to 200 " +
			"(default 50) and offset; document is the dispatch:// address of the issue's decisions document, or null if none stands. " +
			"A retired document stands again if it has a version newer than its latest retirement, or a content-changing update or checkpoint above its retirement's update mark. " +
			"include=open_questions adds open_questions beside them, its open asks whose " +
			"block is in its spec, oldest first, each as GET /api/v2/asks answers it. 404 ISSUE_NOT_FOUND.",
		Going:    goingapi.Declared{Of: "/issues/{key}/decisions/{block_id}", Noun: "decision", Label: "heading"},
		Handler:  (&server{Server: s}).listIssueDecisionsV2,
		Resource: "decisions", Kind: core.KindCollectionForAPI, Key: "{block_id}",
		Query:       apiissues.IssueDecisionsV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: apiissues.IssueDecisionsV2{}},
		Refusals:    core.DocumentRefusals(core.ListRefusals(core.IssueMissingRefusal)...),
		RefusalForm: core.RefusalProblem,
	}
})
