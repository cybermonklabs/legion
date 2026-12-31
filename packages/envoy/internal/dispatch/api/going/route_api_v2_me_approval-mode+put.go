package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/me/approval-mode", Caller: core.CallerRule{Kind: core.CallerPersonalCredentialForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOwnForAPI,
		Description: "Set the caller's approval mode for new command-bar conversations, ask or auto_review, and answer it. " +
			"A run already started, and a later run of its conversation, keep the mode their conversation started with. " +
			"Another mode is 400 RUN_MODE_UNKNOWN.",
		Handler:  (&Server{Server: s}).putGoingApprovalMode,
		Resource: "approval-mode", Kind: core.KindSingletonForAPI,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: goingApprovalModeInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: goingApprovalMode{}},
		Scope: core.ScopeDeploymentForAPI,
		Going: goingapi.Declared{LeftOut: "it sets the person's own approval mode, which decides what the command bar may do without them"},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.RunCredentialNotPersonal, Code: apicode.RunNeedsPersonCredential},
			{Condition: apicode.RunStartWithoutPersonScope, Code: apicode.OAuthScopeRequired},
			{Condition: apicode.GoingRunModeUnknown, Code: apicode.RunModeUnknown},
		},
	}
})
