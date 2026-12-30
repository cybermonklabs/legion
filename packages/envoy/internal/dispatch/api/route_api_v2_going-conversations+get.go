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
			"follow-up continues) with its words' first line (latest_title) and page (latest_context), its number of " +
			"turns, and its newest plan (plan): its number and version, its state, how many changes it holds, how many " +
			"of them wait, how many issues they name, and when it took its state. state=waiting lists only the " +
			"conversations whose newest run waits for the caller on its plan, one for each command-bar plan of the " +
			"caller's Inbox. Another person's conversations are never listed. limit 1 to 200 (default 50) and offset; " +
			"{items, total, limit, offset}.",
		Handler:  s.listGoingConversations,
		Resource: "going-conversations", Kind: kindCollection,
		Query:    goingConversationsQuery{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[goingConversation]{}},
		List:     listBounds{Default: defaultListLimit, Max: maxListLimit},
		Refusals: listRefusals(),
	}
})
