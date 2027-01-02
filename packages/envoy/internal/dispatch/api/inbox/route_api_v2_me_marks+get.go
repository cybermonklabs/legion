package inbox

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/marks", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight:      routing.SightOpenOnly,
		Read:       core.ReadNoHistory,
		OwnerRules: []store.OwnerRule{store.OwnerReadsOwnAgreementTokenNames},
		Description: "The caller's stored marks, of the kind kind= names (issue, agent, artifact, thread, message, ask " +
			"or answer; every kind where it names none), by kind in that order and then by id, the answers by the newest " +
			"agreement. kind= with ids=<id>,<id>... answers one row for each target that ids= names, in that order: its stored " +
			"mark, or its default state where the caller has written none, so one request reads the state of every row a page " +
			"draws. A target that is missing, one that the caller cannot read and an id of the wrong form are left out of the items and of " +
			"total, also where ids= names nothing else; " +
			"the person's own sign-in gets a row for every agent session it names, known or not. ids= without kind= answers the " +
			"stored marks on those ids alone. has=pinned,unread_replies, or one of the two, keeps the marks " +
			"that are pinned or hold an unread reply, any value named being enough, and total counts those alone: a page " +
			"that starts reads the sessions of its sidebar with kind=agent&has=pinned,unread_replies. " + markText +
			"; " + answerMarkText + ". An agent mark is listed for the sessions " +
			"the caller has cleared, read, pinned or holds an unread reply from; a thread mark for the threads the " +
			"caller wrote in or was mentioned in; a mark of any other kind once the caller has written it. It leaves out " +
			"a mark on a thread, issue, artifact, message or ask that the caller can no longer read, and one on an answer of such an ask. Needs the person scope. limit 1 " +
			"to 200 (default 50) and offset; {items, total, " +
			"limit, offset}.",
		Handler:  (&Server{Server: s}).listMarksV2,
		Resource: "marks", Kind: routing.KindCollection, Key: "{kind}/{id}",
		Query:    markListV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[MarkV2]{}},
		Refusals: core.ListRefusals(),
	}
})
