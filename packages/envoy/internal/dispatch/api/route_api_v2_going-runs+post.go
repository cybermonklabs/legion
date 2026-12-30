package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

var goingRunMissingRefusal = apicode.Refusal{Condition: apicode.GoingRunMissing, Code: apicode.GoingRunNotFound}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/going-runs", Caller: callerRule{Kind: callerPersonalCredential}, Versions: onlyV2,
		Going: goingapi.Declared{LeftOut: "it is the command bar's own route"},
		Sight: sightOwn,
		Description: "Queue a command-bar run with the caller's own sign-in or personal token. A follow-up must name the caller's latest ended run in that conversation. " +
			"mode, ask or auto_review, sets the run's approval mode; with none, the run takes the mode of the run it continues, " +
			"else the caller's saved approval mode (GET /api/v2/me/approval-mode).",
		Handler: s.createGoingRun, Resource: "going-runs", Kind: kindCollection, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: goingRunInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: goingrun.Run{}},
		Scope: scopeDeployment,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, goingWordsBlankRefusal, valuePastBoundRefusal, bodyProjectMalformedRefusal, goingRunMissingRefusal,
			actingSessionMismatchRefusal,
			{Condition: apicode.RunCredentialNotPersonal, Code: apicode.RunNeedsPersonCredential},
			{Condition: apicode.GoingRunModeUnknown, Code: apicode.RunModeUnknown},
			{Condition: apicode.GoingRunPredecessorNotLatest, Code: apicode.GoingRunNotLatest},
			{Condition: apicode.GoingRunPredecessorNotEnded, Code: apicode.GoingRunNotEnded},
			{Condition: apicode.GoingRunQueueAtLimit, Code: apicode.GoingRunQueueFull},
		},
	}
})
