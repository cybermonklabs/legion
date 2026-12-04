package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/members", Auth: authAny,
		Read:        readNoHistory,
		Description: "List members in email order as a deployment administrator. limit 1 to 100 (default 100) and offset; {items, total, limit, offset}.",
		Handler:     s.listMembers,
		Resource:    "members", Kind: kindCollection, Key: "{email}",
		Query: pageQuery{}, List: listBounds{Default: maxMemberPage, Max: maxMemberPage},
		Shape:       routeShape{Status: http.StatusOK, Response: page[model.Member]{}},
		OAuthScopes: v2SettlesScope,
		Refusals:    listRefusals(adminRequiredRefusal, databaseUnavailableRefusal),
	}
})
