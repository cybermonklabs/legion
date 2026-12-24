package api

import (
	"net/http"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/work-record/delivery-set", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, Scope: scopeProject, ProjectOf: projectPathIssue,
		Description: "Record the issue's complete delivery set at the record revision the architect read: the " +
			"pull requests that deliver its approved work and the task each serves, bound to the approved " +
			"verification version, or no_repository_change. A later session request for a task of the set makes " +
			"the set obsolete. The Idempotency-Key, a UUID, is the request id; the answer is stored with the set. " +
			"Answers 200 with answer committed, or refused with reason not_custodian, run_epoch_stale, " +
			"mode_epoch_stale, mode_not_a2 or record_revision_stale.",
		Handler: s.putWorkDeliverySet, Resource: "work-delivery-set", Kind: kindComputation,
		Body:     requestBody{Kind: bodyJSON, Type: engineevent.EngineDeliverySetRequest{}, Schema: engineBodySchema("EngineDeliverySetRequest")},
		Shape:    routeShape{Status: http.StatusOK, Response: engineevent.EngineRequestAnswer{}},
		Replay:   replayRecovered(s, s.replayEngineAnswer),
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal},
	}
})
