package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/access-groups", Auth: authAny,
		Read:        readNoHistory,
		Description: "List access groups in name order. limit 1 to 100 (default 100) and offset; {items, total, limit, offset}. A limited member is 403 FULL_MEMBER_REQUIRED.",
		Handler:     s.listAccessGroups,
		Resource:    "access-groups", Kind: kindCollection, Key: "{name}",
		Query: pageQuery{}, List: listBounds{Default: maxAccessGroupPage, Max: maxAccessGroupPage},
		Shape:       routeShape{Status: http.StatusOK, Response: page[model.AccessGroup]{}},
		OAuthScopes: v2PersonScope,
		Refusals:    listRefusals(fullMemberRefusal, databaseUnavailableRefusal),
	}
})
