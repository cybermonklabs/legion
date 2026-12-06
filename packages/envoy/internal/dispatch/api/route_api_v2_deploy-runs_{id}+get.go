package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/deploy-runs/{id}", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/delivery/runs/{id}"),
		Description: "One run of a deploy source's repository of a project with delivery on, by its GitHub run id, with the jobs it ran, by " +
			"start, each with its result and timings. The repositories are those every delivery-on project's deploy " +
			"sources read, so the path names no project. 400 RUN_ID_INPUT for an id that is not " +
			"a positive integer, 404 DEPLOY_RUN_NOT_FOUND for a run of those repositories Dispatch holds no " +
			"record of, 404 DELIVERY_NOT_CONFIGURED when no project has delivery on.",
		Handler:  s.getDeliveryRun,
		Resource: "deploy-runs", Kind: kindItem, Key: "{id}",
		Shape:    routeShape{Status: http.StatusOK, Response: delivery.DeliveryRunDetailView{}},
		IDs:      &idRoute{Reason: "a deploy-repository run id, a positive integer and no uuid at all"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, runIDMalformedRefusal, deployRunMissingRefusal, deliveryUnconfiguredRefusal},
	}
})
