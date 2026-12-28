package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var goingRunMissingRefusal = apicode.Refusal{Condition: apicode.GoingRunMissing, Code: apicode.GoingRunNotFound}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerStatesDerivedGraph, store.OwnerRecordsGoingRunGrant, store.OwnerCountsOwnRuns},
		Method:     http.MethodPost, Pattern: "/going-runs", Caller: callerRule{Kind: callerPersonalCredential}, Versions: onlyV2,
		Sight:       sightOwn,
		Description: "Queue a command-bar run with the caller's own sign-in or personal token. A follow-up must name the caller's latest ended run in that conversation.",
		Handler:     s.createGoingRun, Resource: "going-runs", Kind: kindCollection, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: goingRunInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: goingrun.Run{}},
		Scope: scopeDeployment,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, goingWordsBlankRefusal, valuePastBoundRefusal, bodyProjectMalformedRefusal, goingRunMissingRefusal,
			{Condition: apicode.RunCredentialNotPersonal, Code: apicode.RunNeedsPersonCredential},
			{Condition: apicode.GoingRunModeUnknown, Code: apicode.RunModeUnknown},
			{Condition: apicode.GoingRunPredecessorNotLatest, Code: apicode.GoingRunNotLatest},
			{Condition: apicode.GoingRunPredecessorNotEnded, Code: apicode.GoingRunNotEnded},
			{Condition: apicode.GoingRunQueueAtLimit, Code: apicode.GoingRunQueueFull},
		},
	}
})
