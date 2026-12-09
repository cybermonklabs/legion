package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/work/{id}/transitions", Auth: authAny, Versions: onlyV2,
		Description: "Prepare and commit an operation-bound management/reparenting decision, or prepare a disposition for the single selection writer. " +
			"Source and destination full-claim consent and the immutable prepared source-state reference are checked under all owner locks. " +
			"Every referenced parent/destination names its expected management revision. A handover preserves the running execution reservation and original source identity. " + canonicalWriteDescription,
		Handler: s.postWorkTransition, Resource: "transitions", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: canonicalTransitionInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: model.WorkOperationReceipt{}, Also: []routeAnswer{{Status: http.StatusAccepted, Body: model.WorkOperationReceipt{}}}},
		Scope: scopeProject, ProjectOf: projectPathCanonicalWork,
		IDs:      &idRoute{Reason: "the canonical WorkID of original work, not a document or daemon task/run id; prefixes are not accepted"},
		Replay:   replayRecovered(s, s.replayWorkOperation),
		Refusals: canonicalWriteRefusals(),
	}
})
