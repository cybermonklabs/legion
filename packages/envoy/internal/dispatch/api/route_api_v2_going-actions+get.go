package api

import (
	"fmt"
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/going-actions", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET " + goingCataloguePath),
		// The description names no count of the tool specs, as goingCatalogueDescription says.
		Description: fmt.Sprintf("The catalogue of operations an agent may propose on Dispatch's graph, at their /api/v2 "+
			"routes: every tool spec agents operate Dispatch with that writes but %s%s, "+
			"each carried whole - its own name (action), its own description, the arguments it takes (request), each "+
			"with the bounds its spec states, min and max (a text's length in UTF-16 units, a list's count of items or a "+
			"number's value, both left out where it states none), with "+
			"an example call, the /api/v2 rows it writes in the order a call is matched against them (routes), "+
			"and the graph relations its verbs write. A route's body is the fixed part of "+
			"the body a call of it sends beside the action's arguments, such as {\"state\": \"resolved\"} on PUT "+
			"/api/v2/asks/{id}/state; an argument that picks between two routes of one action "+
			"is sent to neither. "+
			"It leaves them out on purpose: %s. The actions are on one page unless the "+
			"request names a limit (any of 1 or more) or an offset; {items, total, limit, offset}. "+
			"The catalogue reads packages/contracts/src/dispatch-tools.ts. total counts its actions. "+
			"The server refuses to mount a catalogue naming an unknown route, a non-write route or an unbound path placeholder. "+
			"It also refuses bindings to nonexistent placeholders or tool arguments, unknown selector arguments, fixed body members that duplicate arguments, and unknown tools. "+
			"A relation must be a structural edge kind or a block[] attribute. "+
			"The catalogue test reports writes that no action performs, but uncovered writes do not prevent mounting. "+
			"The excluded tools' writes, dispatch_api aside, and the document header's review route are intentionally absent. "+
			"An absent action cannot be performed through the catalogue. Model choice quality as the list grows is unmeasured.",
			goingToolsLeftOutNames(), goingToolsAwaitingV2(), goingToolsLeftOutReasons()),
		Handler:  s.listGoingActionsV2,
		Resource: "going-actions", Kind: kindCollection,
		Query:    goingActionsV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[goingActionV2]{}},
		List:     listBounds{Whole: true},
		Refusals: listRefusals(),
	}
})
