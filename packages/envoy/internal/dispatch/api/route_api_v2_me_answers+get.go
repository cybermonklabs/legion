package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/me/answers", Caller: callerRule{Kind: callerPerson}, Versions: onlyV2,
		Sight: sightUntilPrivate,
		Read:  s.declaredRead("GET /api/v1/me/answers"),
		Description: "The caller's own answers and replies on asks across issues and project documents, newest " +
			"first, keyed by kind: an answer item carries the ask.answered event's answer, whether it is still the " +
			"ask's current one, the id of that event, the personal token it was made through, and the caller's agree " +
			"mark on it; a reply item carries the reply. Each item has the ask's question, state, owner, deep link " +
			"and the person it waits on. An item is listed and counted only while the caller's credential sees the " +
			"ask's project. The answers and their marks are read in one snapshot. Needs the person " +
			"scope. limit 1 to 200 (default 50) and offset; {items, total, limit, offset}.",
		Handler:  s.listMyAnswersV2,
		Resource: "answers", Kind: kindCollection,
		Query:    myAnswersV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[myAnswerItemV2]{}},
		List:     listBounds{Default: myAnswersDefaultLimit, Max: myAnswersMaxLimit},
		Refusals: listRefusals(),
	}
})
