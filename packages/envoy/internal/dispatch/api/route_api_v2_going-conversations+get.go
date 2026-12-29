package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/going-conversations", Caller: callerRule{Kind: callerPerson}, Versions: onlyV2,
		Sight: sightOwn,
		Read:  readNoHistory,
		Description: "The caller's own command-bar conversations, the one whose last turn was saved most recently first. " +
			"Each is kept for 7 days after its last saved turn (kept_until), and Undo of its changes is offered as long. " +
			"An item has the first run's words as its title, the page and item it was asked on (context), the state of " +
			"its newest run (working, waiting for the caller, done, failed or stopped), that run's ID (latest, the run a " +
			"follow-up continues), its number of turns, and the count of its newest plan's changes. Another person's " +
			"conversations are never listed. limit 1 to 200 (default 50) and offset; {items, total, limit, offset}.",
		Handler:  s.listGoingConversations,
		Resource: "going-conversations", Kind: kindCollection,
		Query:    goingConversationsQuery{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[goingConversation]{}},
		List:     listBounds{Default: defaultListLimit, Max: maxListLimit},
		Refusals: listRefusals(),
	}
})
