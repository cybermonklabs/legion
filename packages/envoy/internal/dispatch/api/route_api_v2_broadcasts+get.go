package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/broadcasts", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/broadcasts"),
		Description: "The broadcasts, which need the messages scope, newest first, each " +
			"with recipients, how many sessions it reached, and replies, how many of them answered. limit 1 " +
			"to 200 (default 50) and offset.",
		Handler:  s.listBroadcastsV2,
		Resource: "broadcasts", Kind: kindCollection, Key: "{id}",
		Query:       broadcastsV2Query{},
		Shape:       routeShape{Status: http.StatusOK, Response: page[broadcastSummary]{}},
		OAuthScopes: routeScopeSet{model.ScopeMessages},
		Refusals:    listRefusals(),
	}
})
