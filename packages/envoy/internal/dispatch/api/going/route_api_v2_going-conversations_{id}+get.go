package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/going-conversations/{id}", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOwnForAPI, OnRequestPool: true,
		Description: "Read the caller's conversation, whose ID is the ID of its first run: its summary as the list shows it, " +
			"and its newest 50 turns, the oldest first. Each turn is a run with its context, the notes of its steps, " +
			"the frames it sent (replies, blocks and its end, as GET /api/v2/going-runs/{id}/events streams them), its " +
			"latest plan with each change's result, and whether its changes can still be undone. A missing or expired " +
			"conversation, the ID of a later run and another person's conversation all return 404.",
		Handler: (&Server{Server: s}).getGoingConversation, Resource: "going-conversations", Kind: core.KindItemForAPI, Key: "{id}",
		Read: core.ReadNoHistory, Shape: core.RouteShape{Status: http.StatusOK, Response: goingConversationRead{}},
		IDs:      &core.IdRoute{Reason: "the handler reads the exact UUID for the conversation's owner only"},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, goingRunMissingRefusal},
		Going:    goingapi.Declared{LeftOut: "it is the command bar's own route"},
	}
})
