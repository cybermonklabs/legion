package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/me/agreements",
	Caller:      callerRule{Kind: callerPerson},
	Sight:       sightUntilPrivate,
	Description: "List the caller's agree marks, newest first. Each row gives the ask, the marked answer's event ID and time, and the mark's time. Current stays true through consecutive same-value writes. Change gives the event ID, time and actor of the first answer that superseded the marked answer. If an agent made the mark, through_token names its session and, for a personal token, its token_name. The ask filter takes a comma-separated list of at most 200 ask IDs. Page with limit (1 to 200, default 50) and offset. {rows, total, limit, offset}.",
	Handler:     (*server).listMyAgreements,
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: model.MyAgreementsResponse{}, Params: myAgreementsQuery{}},
})
