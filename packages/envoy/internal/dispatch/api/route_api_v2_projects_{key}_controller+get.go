package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/controller", Caller: callerRule{Kind: callerSignedIn},
		Sight: sightPath,
		Description: "Read the current Legion controller record for this project. Session is null if there is no controller. " +
			"Written_at is the time of the last session change, or null if the session has never changed. " +
			"Revision is the highest accepted daemon revision, or null before the first publication. A manual clear does not change it. " +
			"A missing or invisible project is 404 PROJECT_NOT_FOUND.",
		Handler:  s.getProjectController,
		Read:     readNoHistory,
		Shape:    routeShape{Status: http.StatusOK, Response: projectControllerRecord{}},
		Resource: "controller", Kind: kindSingleton,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal},
	}
})
