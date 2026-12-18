package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/search-records/{id}/opened-hits", Caller: callerRule{Kind: callerSignedIn},
		Sight: sightFiltered,
		Description: "Record a hit the caller opened from one of its own searches, the search whose answer carried " +
			"search_id {id}: kind and id name the hit as the answer named it, and rank is its 1-based place in the " +
			"answer's results plus the answer's offset, not its place on screen. Answers 201 the stored hit, one row " +
			"for each request it takes; the command bar sends one for each result a person opens. 404 " +
			"SEARCH_RECORD_NOT_FOUND for an id no search record has, which the id of a search whose record is not " +
			"stored yet gets too: a search stores its record once it has answered, so a hit opened at once may be sent " +
			"again a moment later, under a new Idempotency-Key. 403 SEARCH_RECORD_NOT_YOURS for a search another " +
			"caller made, and 409 OPENED_HIT_NOT_AT_RANK for a hit the search's record does not hold at that rank; " +
			"each refusal stores nothing." +
			" Send {kind, id, rank} for a hit in the caller's own search, with its search_id in the path. rank is " +
			"the hit's 1-based position in results plus offset. The response is 201 with {search_id, rank, kind, " +
			"id, opened_at}. A hit belongs to the caller's search, not to a project. A project-scoped credential " +
			"can report hits from its own searches.",
		Handler:  s.createSearchOpenedHit,
		Resource: "opened-hits", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: searchOpenedHitInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: searchOpenedHit{}},
		// An opened hit belongs to the caller's own search rather than to any project: a search
		// may span every project, and its record names none. The handler holds the write to its
		// caller, refusing a search another caller made (SEARCH_RECORD_NOT_YOURS), as the
		// caller-private me rows are held to theirs, so a credential that names one project
		// reports the hits of its own searches as any other caller does.
		Scope: scopeSession,
		IDs:   &idRoute{Reason: "a search record id: the search_id one search's answer carried"},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.SearchRecordMissing, Code: apicode.SearchRecordNotFound},
			{Condition: apicode.SearchRecordOfAnotherCaller, Code: apicode.SearchRecordNotYours},
			{Condition: apicode.OpenedHitNotAtItsRank, Code: apicode.OpenedHitNotAtRank},
		},
	}
})
