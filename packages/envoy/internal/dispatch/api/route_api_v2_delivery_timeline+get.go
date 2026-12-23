package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/delivery/timeline", Auth: authAny,
		Sight:       sightUntilPrivate,
		Read:        readEntry{Writes: readWritesState, AsOf: asOfNoHistory, WriteNote: "When a deploy run has no configured production job, or its production job has no configured apply step, the read inserts a delivery_run_warnings row on the request's context (firstToWarn, on conflict doing nothing), once per process for each run and configuration."},
		Description: "The delivery timeline within [from, to) (default the last 7 days), the search q (title or PR id) and the given facets (repeatable repo, parent_agent, session, issue, priority (P0-P3, the priority the PR's issue resolves to: its own, else that of the nearest issue above it that has one), component (a parent includes its children), author, rework, deployed; __no_issue__, __no_priority__, __no_component__ and __no_session__ select by cause): merges with each PR's issue title, priority (that resolved priority's label) with priority_from (the key of the issue it comes from, null where it is the issue's own) and effective components, successful production deploys, each with every window PR attributed to its deploy, pipeline failures with each run's production job and failing step, and merged work waiting to deploy, each PR's deployed_status (deployed, waiting, not_tracked) computed from stored facts and lead_timed (whether its lead time to production is known: false for a PR merged before its repository's first recorded deploy, which reads deployed all the same, and for one with no deploy; a Dispatch of the release before sends none, which a reader takes as true); facet_counts (each facet counted with every other facet applied and its own ignored), color_counts (with none applied), the components and issue titles the window names, and data freshness; 404 DELIVERY_NOT_CONFIGURED without a delivery_settings row.",
		Handler:     s.getDeliveryTimeline,
		Query:       deliveryWindowQuery{},
		Shape: routeShape{
			Status: http.StatusOK, Response: delivery.DeliveryTimelineResponse{},
			NoETag: "Its window's to defaults to the clock (parseDeliveryWindow).",
		},
		OfINFRA979: true,
	}
})
