package graph

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/nodes", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightFiltered, OnRequestPool: true,
		OwnerRules: []store.OwnerRule{store.OwnerJudgesPersonPage},
		Read:       s.DeclaredRead("GET /api/v1/people/{login}/nodes"),
		Description: "The nodes of one person, newest first, read from the node and tuple store across projects: " +
			"what they wrote and what reached a session of theirs, but for a session that the reader may not see. person=<login> names the person and is required " +
			"(400 INVALID_QUERY without it). Each row carries the node's kind and id, the relations that put it on " +
			"the list (authored_by, delivered_to, or both), the first line of its text, when it was written and the " +
			"dashboard path it opens at. A caller that sent Dispatch-Trees: 1 is also given title_tree on each row " +
			"with a title: the title as the tree a reader is shown. A comment its author edited carries edited_at, " +
			"and one its author deleted " +
			"keeps its row with deleted_at and deleted_by and an empty title. project=<key>, repeatable, keeps the " +
			"rows of each project it names; none " +
			"keeps every project's (400 INVALID_PROJECT for a value that is no project key). {items, total, limit, " +
			"offset}, limit 1 to 200 (default 50). Needs the person scope. A person none of whose nodes the reader " +
			"may see, a login nobody holds among them, lists no row, so the answer never says whether that person " +
			"exists; the reader's own login lists the rows they may see. GET /api/v1/people/{login}/nodes answers " +
			"the same rows under rows, and a 404 where the reader may see none of another person's nodes.",
		Handler:  (&Server{Server: s}).listPersonNodesV2,
		Resource: "nodes", Kind: routing.KindCollection, CrossProject: true,
		Query:    personNodesV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[PersonNode]{}},
		Deadline: personNodesReadBound,
		Refusals: core.ListRefusals(core.QueryProjectMalformedRefusal, apicode.Refusal{Condition: apicode.PersonUnnamed, Code: apicode.InvalidQuery}),
	}
})
