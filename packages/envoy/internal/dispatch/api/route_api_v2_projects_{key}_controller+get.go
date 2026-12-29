package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/controller", Caller: callerRule{Kind: callerSignedIn},
		Sight: sightPath,
		Description: "Read the current Legion controller record for this project. Status_session identifies the registered controller for status writes. " +
			"Session identifies the controller for P0 writes. Either can be null when no session holds that authority. " +
			"Written_at is the time session last changed, or null if it has never changed. " +
			"Revision is the highest accepted daemon revision, or null before the first publication. A manual clear does not change it. " +
			"A missing or invisible project is 404 PROJECT_NOT_FOUND.",
		Handler:  s.getProjectController,
		Read:     readNoHistory,
		Shape:    routeShape{Status: http.StatusOK, Response: projectControllerRecord{}},
		Resource: "controller", Kind: kindSingleton,
		Refusals:    []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal},
		RefusalForm: RefusalProblem,
	}
})
