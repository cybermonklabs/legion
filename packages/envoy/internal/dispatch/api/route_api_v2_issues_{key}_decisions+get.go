package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/decisions", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Read:  declaredRead("GET /api/v1/issues/{key}/decisions"),
		Description: "The issue's decision entries, with the same members and order as GET /api/v1/issues/{key}/decisions: " +
			"decision blocks and asks in any state but gone, with their document, decider, readings and the state of each " +
			"entry and reading. Entries are returned whole on each page. view=spec-marks returns only entries that shaped " +
			"a block of the primary document, with an empty items list. Otherwise items pages each live `decision` block " +
			"and each answered ask in entry order by its ref, with its block, text and text_sha256 (a decision's " +
			"own words, none of the readings it closes with), kind agent for a decision and person for an answered ask " +
			"or a decision a person decided that nobody kept, the asks it came from, its uncertainty, whether it is " +
			"replaced, the version its words last changed in, the keep a person recorded, whether it waits for review, " +
			"and one link per spec node it shaped, each stale when the decision's words changed after the tie and the " +
			"node's text has not changed since. No read answers from the text of a decisions document. limit 1 to 200 " +
			"(default 50) and offset; document is the dispatch:// address of the issue's decisions document, or null if none stands. " +
			"A retired document stands again if it has a version newer than its latest retirement, or a content-changing update or checkpoint above its retirement's update mark. " +
			"include=open_questions adds open_questions beside them, its open asks whose " +
			"block is in its spec, oldest first, each as GET /api/v2/asks answers it. 404 ISSUE_NOT_FOUND.",
		Handler:  s.listIssueDecisionsV2,
		Resource: "decisions", Kind: kindCollection, Key: "{ref}",
		Query:    issueDecisionsV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: issueDecisionsV2{}},
		Refusals: documentRefusals(listRefusals(issueMissingRefusal)...),
	}
})
