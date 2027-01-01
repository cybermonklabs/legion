package going

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingrun"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/ownerrule"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var goingRunMissingRefusal = apicode.Refusal{Condition: apicode.GoingRunMissing, Code: apicode.GoingRunNotFound}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/going-runs", Caller: routing.Caller{Kind: routing.CallerPersonalCredential}, Versions: routing.OnlyV2,
		Sight:      routing.SightOwn,
		OwnerRules: []ownerrule.Rule{store.OwnerChecksGoingRunLimits, store.OwnerRecordsGoingRunGrant},
		Description: "Queue a command-bar run with the caller's own sign-in or personal token. A follow-up must name the caller's latest ended run in that conversation. " +
			"Once a project is private, a context that names a project or an issue which doesn't exist, or which the caller doesn't see, gets 404 PROJECT_NOT_FOUND or 404 ISSUE_NOT_FOUND and records nothing. " +
			"A limited member is held to this while every project is public too.",
		Handler: (&Server{Server: s}).createGoingRun, Resource: "going-runs", Kind: routing.KindCollection, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: goingRunInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: goingrun.Run{}},
		Scope: routing.ScopeDeployment,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, goingWordsBlankRefusal, core.ValuePastBoundRefusal, bodyProjectMalformedRefusal, goingRunMissingRefusal,
			core.ProjectMissingRefusal, documentkit.IssueMissingRefusal, core.ActingSessionMismatchRefusal,
			{Condition: apicode.RunCredentialNotPersonal, Code: apicode.RunNeedsPersonCredential},
			{Condition: apicode.RunStartWithoutPersonScope, Code: apicode.OAuthScopeRequired},
			{Condition: apicode.GoingRunModeUnknown, Code: apicode.RunModeUnknown},
			{Condition: apicode.GoingRunPredecessorNotLatest, Code: apicode.GoingRunNotLatest},
			{Condition: apicode.GoingRunPredecessorNotEnded, Code: apicode.GoingRunNotEnded},
			{Condition: apicode.GoingRunQueueAtLimit, Code: apicode.GoingRunQueueFull},
		},
	}
})
