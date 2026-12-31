package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/marks", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Read:  core.ReadNoHistory,
		Description: "The caller's stored marks, of the kind kind= names (issue, agent, document, thread, message " +
			"or ask; every kind where it names none), each of the ids id= names (repeatable; every id where it names " +
			"none), by kind in that order and then by id. " + markText + ". An agent mark is listed for the sessions " +
			"the caller has cleared, read, pinned or holds an unread reply from; a thread mark for each thread the caller " +
			"can still read and joined by writing or being mentioned; a mark of any other kind once the caller has written it, while " +
			"they can read what it marks. An agent mark on a session they cannot read stays for the person alone, with no unread reply. Needs the person scope. limit 1 " +
			"to 200 (default 50) and offset; {items, total, " +
			"limit, offset}.",
		Handler:  (&server{Server: s}).listMarksV2,
		Resource: "marks", Kind: core.KindCollectionForAPI, Key: "{kind}/{id}",
		Query:       markListV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[core.MarkV2]{}},
		Refusals:    core.ListRefusals(),
		RefusalForm: core.RefusalProblem,
	}
})
