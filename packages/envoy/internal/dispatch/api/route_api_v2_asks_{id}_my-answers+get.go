package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/asks/{id}/my-answers", Caller: callerRule{Kind: callerPerson}, Versions: onlyV2,
		Sight: sightPath,
		Read:  readNoHistory,
		Description: "The caller's own answers and replies on one ask, newest first. Each answer names its original " +
			"answer event ID. The limit is 1 to 200, with a default of 50.",
		Handler:  s.listMyAskAnswersV2,
		Resource: "answers", Kind: kindCollection,
		Query:    myAnswersV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[myAskAnswerRow]{}},
		List:     listBounds{Default: myAnswersDefaultLimit, Max: myAnswersMaxLimit},
		IDs:      v2AskIDs(),
		Refusals: append(listRefusals(), askMissingRefusal),
	}
})
