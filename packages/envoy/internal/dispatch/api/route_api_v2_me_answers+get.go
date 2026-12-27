package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/me/answers", Caller: callerRule{Kind: callerPerson}, Versions: onlyV2,
		Sight: sightUntilPrivate,
		Read:  declaredRead("GET /api/v1/me/answers"),
		Description: "The caller's own answers and replies on asks across issues, project documents and the files " +
			"of agents' conversations, newest first, keyed by kind: an answer item carries the ask.answered event's " +
			"answer, whether it is still the ask's current one, the id of that event, the personal token it was " +
			"made through, and the caller's agree mark on it; a reply item carries the reply. Each item has the ask's " +
			"question, state, owner, deep link and the person it waits on. An item on an ask on a file an agent's " +
			"conversation holds has an owner that names neither an issue nor a document, and its ref is that " +
			"conversation's live view, /agents/<session_id>/live. The answers and their marks are read in one " +
			"snapshot. Needs the person scope. limit 1 to 200 (default 50) and offset; {items, total, limit, offset}.",
		Handler:  s.listMyAnswersV2,
		Resource: "answers", Kind: kindCollection,
		Query:    myAnswersV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[myAnswerItemV2]{}},
		List:     listBounds{Default: myAnswersDefaultLimit, Max: myAnswersMaxLimit},
		Refusals: listRefusals(),
	}
})
