package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/me/approval-mode", Caller: callerRule{Kind: callerPersonalCredential}, Versions: onlyV2,
		Sight: sightOwn,
		Description: "Set the caller's approval mode for new command-bar conversations, ask or auto_review, and answer it. " +
			"A run already started, and a later run of its conversation, keep the mode their conversation started with. " +
			"Another mode is 400 RUN_MODE_UNKNOWN.",
		Handler:  s.putGoingApprovalMode,
		Resource: "approval-mode", Kind: kindSingleton,
		Body:  requestBody{Kind: bodyJSON, Type: goingApprovalModeInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: goingApprovalMode{}},
		Scope: scopeDeployment,
		Going: goingapi.Declared{LeftOut: "it sets the person's own approval mode, which decides what the command bar may do without them"},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.GoingRunModeUnknown, Code: apicode.RunModeUnknown},
		},
	}
})
