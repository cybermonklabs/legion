package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/going-actions", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET " + goingCataloguePath),
		// The description names no count and no list of the tools it serves: it is committed in
		// the OpenAPI documents, where either would change with each row added to
		// goingToolRoutesV2. The answer's total is the count.
		Description: "The catalogue of operations an agent may propose on Dispatch's graph, at their /api/v2 " +
			"routes: the tool specs that write whose /api/v2 rows this server's catalogue table holds, never " +
			"dispatch_review or dispatch_project_update. Each is " +
			"carried whole - its own name (action), its own description, the arguments it takes (request), each " +
			"with the bounds its spec states, min and max (a text's length in UTF-16 units, a list's count of items or a " +
			"number's value, both left out where it states none), with " +
			"an example call, the /api/v2 rows it writes in the order a call is matched against them (routes), " +
			"and the graph relations its verbs write. A route's body is the fixed part of " +
			"the body a call of it sends beside the action's arguments, such as {\"state\": \"resolved\"} on PUT " +
			"/api/v2/asks/{id}/state; an argument that picks between two routes of one action " +
			"is sent in neither body. A route a call takes by whether it names an argument carries that " +
			"argument (when_argument) and when_present, true for the calls that name it and false for those " +
			"that do not. A route's headers name each request header it sends and the argument whose value " +
			"the header carries, which no body carries, and its description says both: a dispatch_edit_comment " +
			"call naming etag takes PUT /api/v2/comments/{id}/body and sends etag as If-Match, and one naming " +
			"none takes PATCH /api/v2/comments/{id}. " +
			"A review records an approval or a changes request in a person's name, " +
			"dispatch_project_update turns a check of a project on or off, and the loop that proposes operations " +
			"must never propose either. The actions are on one page unless the " +
			"request names a limit (any of 1 or more) or an offset; {items, total, limit, offset}.",
		Handler:  s.listGoingActionsV2,
		Resource: "going-actions", Kind: kindCollection,
		Query:    goingActionsV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[goingActionV2]{}},
		List:     listBounds{Whole: true},
		Refusals: listRefusals(),
	}
})
