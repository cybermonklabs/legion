package inbox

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
			"none), by kind in that order and then by id. has=pinned,unread_replies, or one of the two, keeps the marks " +
			"that are pinned or hold an unread reply, any value named being enough, and total counts those alone: a page " +
			"that starts reads the sessions of its sidebar with kind=agent&has=pinned,unread_replies. " + markText +
			". An agent mark is listed for the sessions " +
			"the caller has cleared, read, pinned or holds an unread reply from; a thread mark for the threads the " +
			"caller wrote in; a mark of any other kind once the caller has written it. It leaves out " +
			"a mark on a thread, issue, document, message or ask that the caller can no longer read. Needs the person scope. limit 1 " +
			"to 200 (default 50) and offset; {items, total, " +
			"limit, offset}.",
		Handler:  (&Server{Server: s}).listMarksV2,
		Resource: "marks", Kind: core.KindCollectionForAPI, Key: "{kind}/{id}",
		Query:    markListV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[core.MarkV2]{}},
		Refusals: core.ListRefusals(),
	}
})
