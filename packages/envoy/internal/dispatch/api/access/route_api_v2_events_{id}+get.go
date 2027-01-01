package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/events/{id}", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightFilteredForAPI,
		Read:  core.ReadNoHistory,
		Description: "Read one ask lifecycle event by its exact log id, through the safe horizon. Requires assignee=me " +
			"and kind=ask or approval. The ask must have been on the caller's turn when the event was written, " +
			"including when an answer or resolution ended that turn. Each repeated project adds a project to include. " +
			"Each repeated exclude_project removes a project. exclude_question_prefix skips questions beginning with that literal text. " +
			"The payload names the question's document as artifact_slug and an approval's documents by slug when available. " +
			"A missing event, one outside the selection or one whose project the caller cannot read returns 404 NOT_FOUND.",
		Handler:  (&Server{Server: s}).getAskEvent,
		Resource: "events", Kind: core.KindItemForAPI, Key: "{id}",
		Query: askEventDetailQuery{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.Event{}},
		IDs:   &core.IDRoute{Reason: "an exact integer event log id"},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.EventIDMalformed, Code: apicode.InvalidQuery},
			{Condition: apicode.AskEventOutOfScope, Code: apicode.NotFound},
		},
	}
})
