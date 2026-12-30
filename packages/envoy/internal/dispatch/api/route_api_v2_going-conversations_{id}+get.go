package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/going-conversations/{id}", Caller: callerRule{Kind: callerPerson}, Versions: onlyV2,
		Sight: sightOwn,
		Description: "Read the caller's conversation, whose ID is the ID of its first run: its summary as the list shows it, " +
			"and its newest 50 turns, the oldest first. Each turn is a run with its context, the notes of its steps, " +
			"the frames it sent (replies, blocks and its end, as GET /api/v2/going-runs/{id}/events streams them), its " +
			"latest plan with each change's result, and whether its changes can still be undone. A missing or expired " +
			"conversation, the ID of a later run and another person's conversation all return 404.",
		Handler: s.getGoingConversation, Resource: "going-conversations", Kind: kindItem, Key: "{id}",
		Read: readNoHistory, Shape: routeShape{Status: http.StatusOK, Response: goingConversationRead{}},
		IDs:      &idRoute{Reason: "the handler reads the exact UUID for the conversation's owner only"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, goingRunMissingRefusal},
	}
})
