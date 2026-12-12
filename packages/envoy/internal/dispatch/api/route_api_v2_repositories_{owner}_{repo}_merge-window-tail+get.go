package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/merge-window-tail", Auth: authAny, Versions: onlyV2,
		Read:        declaredRead("GET /api/v1/merge-window/repos/{owner}/{name}/tail"),
		Description: mergeWindowTailDescription("{owner}/{repo}"),
		Handler:     s.getMergeWindowTailV2,
		Resource:    "merge-window-tail", Kind: kindSingleton,
		Shape: routeShape{
			Status: http.StatusOK, Response: delivery.WindowTail{},
			NoETag: "Its made_at is the clock (delivery.ReadWindowTail), so it moves on every read.",
		},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, mergeWindowRepositoryNotServedRefusal},
	}
})
