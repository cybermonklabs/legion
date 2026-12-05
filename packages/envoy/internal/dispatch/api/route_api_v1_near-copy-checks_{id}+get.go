package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/near-copy-checks/{id}",
	Auth:        authAny,
	Description: "One near-copy gate answer by id (an issue create's or an agent session's ask create's): the row GET /api/v1/near-copy-checks lists (restricted_candidates filtered to what the reader may read by project and by the item rule), with spec, the spec as sent, on a refused issue row alone (absent on every other row, every ask row included; empty for a refused issue create that sent none); 404 NEAR_COPY_CHECK_NOT_FOUND when there is none, 400 NEAR_COPY_CHECK_ID_INPUT for an id that is not a uuid.",
	Handler:     (*server).getNearCopyCheck,
	Successor:   successorIs(http.MethodGet, "/near-copy-checks/{id}"),
	ID:          &idRoute{Reason: "a near-copy check id: one answer of the near-copy gate"},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: model.NearCopyCheck{}},
})
