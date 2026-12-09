package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/workgraph"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/work/{id}/reservations", Auth: authAny, Versions: onlyV2,
		Description: "Acquire, consume or release one management/execution reservation at its exact expected_revision. " +
			"Consume pins the actual original holder claim/start and step_ref. A workflow owns no execution reservation. " +
			"The acknowledge action instead names the pending operation_id, its digest and participant kind (source, manager, management or execution). " +
			"It names holder_claim_issue and the exact opaque holder_claim for a manager or holder acknowledgement; source consent has neither. " +
			"The credential and canonical provenance supply authority. A proposed target is eligible only after the recorded source writer authorizes that qualified target in this operation. " +
			"A standing reservation is no future-operation approval. " + canonicalWriteDescription,
		Handler: s.postWorkReservation, Resource: "reservations", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: canonicalReservationInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: workgraph.WorkOperationReceipt{}, Also: []routeAnswer{{Status: http.StatusAccepted, Body: workgraph.WorkOperationReceipt{}}}},
		Scope: scopeProject, ProjectOf: projectPathCanonicalWork,
		IDs:      &idRoute{Reason: "the canonical WorkID of original work, not a document or daemon task/run id; prefixes are not accepted"},
		Replay:   replayRecovered(s, s.replayWorkOperation),
		Refusals: canonicalWriteRefusals(),
	}
})
