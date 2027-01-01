package api

import (
	"net/http"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type eventsQuery struct {
	core.OwnerEventListQuery `dispatch:"private"`
	Offset                   int     `query:"offset"`
	Issue                    *string `query:"issue"`
	Artifact                 *string `query:"artifact"`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	log, issue, document := apiaccess.EventLogEntry(s), apiissues.IssueEventsEntry(s), apidocuments.ArtifactEventsEntry(s)
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/events", Versions: routing.OnlyV2,
		Description: "Page events: those of the whole log, or with issue=<key> those of one issue, or with artifact=<id> those of one document of a project. " +
			"issue cannot go with artifact. Position: id, each event's id. after=<id> keeps the events above it and before=<id> those below it, both " +
			"together a window. sort=id (the default, oldest first) or -id; with no sort, a before alone reads down from it, newest first. An after " +
			"past the newest event answers an empty page, and a position that is no integer of 0 or more is 400 POSITION_INVALID naming the " +
			"parameter. The answer is {items, total, limit, offset, next}. total is always null, since counting the log costs about ten times its page. " +
			"next is the address of the next page, to be sent as it stands, and null on the last page; a reader that waits for later events sends " +
			"the id of its last one as after. An event's actor carries proven: true when the credential of the write it records proved it (a " +
			"browser's person, a broker-issued token's session), and no proven when the request only named it or the event was written before " +
			"Dispatch recorded the mark. " + core.EventDocumentsText + " With neither issue nor artifact: " + log.Description +
			" With issue: " + issue.Description + " With artifact: " + document.Description,
		Resource: "events", Kind: routing.KindLog, Position: core.EventIDPosition,
		Query:       eventsQuery{},
		List:        routing.ListBounds{Default: core.MaxEventReplay, Max: core.MaxEventReplay},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.EventList{}},
		RefusalForm: routing.RefusalProblem,
		By:          core.CaseChoice{Sent: []string{"issue", "artifact"}, None: "all"},
		Cases: core.Cases{
			"all":      {Entry: log},
			"issue":    {Entry: issue, Path: map[string]string{"key": "issue"}},
			"artifact": {Entry: document, Path: map[string]string{"id": "artifact"}},
		},
	}
})
