package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/work-selections", Auth: authAny, Versions: onlyV2,
		Description: "Atomically select original public source coordinates and definitions, bindings, reservations and dispositions under the expected composition and per-work revisions. " +
			"The existing original composition workflow receives one selection fact, including an empty selection. " + canonicalWriteDescription,
		Handler: s.postWorkSelection, Resource: "work-selections", Kind: kindCollection,
		Body:     requestBody{Kind: bodyJSON, Type: canonicalSelectionInput{}},
		Shape:    routeShape{Status: http.StatusOK, Response: model.WorkOperationReceipt{}, Also: []routeAnswer{{Status: http.StatusAccepted, Body: model.WorkOperationReceipt{}}}},
		Scope:    scopeProjectInBody,
		Replay:   replayRecovered(s, s.replayWorkOperation),
		Refusals: canonicalWriteRefusals(),
	}
})
