package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/nodes", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/people/{login}/nodes"),
		Description: "The nodes of one person, newest first, read from the node and tuple store across projects: " +
			"what they wrote and what reached a session of theirs. Current authored_by tuples identify what they " +
			"wrote. delivered_to tuples identify what reached sessions the server proved theirs through alias_of. " +
			"Every row passes its kind's visibility rule, and gone nodes are excluded. " +
			"person=<login> names the person, trimmed with ASCII letters lowered, and is required " +
			"(400 INVALID_QUERY without it). Each row carries the node's kind and id, the relations that put it on " +
			"the list (authored_by, delivered_to, or both), the first line of its text, when it was written, the " +
			"dashboard path it opens at, and the node's state and visibility (author only on its author's own page, " +
			"since a node reserved for its author is on no other). A node with no stored state or visibility " +
			"reports live and project. The visible kinds are comments, issue-owned lenses, findings, risks and " +
			"constraints, and command-bar runs (interaction). Lenses, findings, risks and constraints open their " +
			"issue's page. An interaction's title is the first line of its words, and its href is empty. " +
			"Unsupported kinds are skipped. An interaction is visible only to the exact credential that asked it. " +
			"A person's cookie lists none of their personal token's runs, and the token lists none of the cookie's. " +
			"The visibility predicate uses the requesting credential, not merely the person it acts for. " +
			"A caller that sent Dispatch-Trees: 1 is also " +
			"given title_tree on each row with a title: the title as the tree a reader is shown. A comment its " +
			"author edited carries edited_at, and one its author deleted " +
			"keeps its row with deleted_at and deleted_by and an empty title. project=<key>, repeatable, keeps the " +
			"rows of each project it names; none " +
			"keeps every project's (400 INVALID_PROJECT for a value that is no project key). {items, total, limit, " +
			"offset}, limit 1 to 200 (default 50). Needs the person scope. A person none of whose nodes the reader " +
			"may see, a login nobody holds among them, lists no row, so the answer never says whether that person " +
			"exists or holds a hidden node; the reader's own login lists the rows they may see. " +
			"GET /api/v1/people/{login}/nodes answers " +
			"the same rows under rows, and a 404 where this lists none for another login.",
		Handler:  s.listPersonNodesV2,
		Resource: "nodes", Kind: kindCollection, CrossProject: true,
		Query:       personNodesV2Query{},
		Shape:       routeShape{Status: http.StatusOK, Response: page[personNode]{}},
		OAuthScopes: routeScopeSet{model.ScopePerson},
		Refusals:    listRefusals(queryProjectMalformedRefusal),
	}
})
