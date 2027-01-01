package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var goingRunMissingRefusal = apicode.Refusal{Condition: apicode.GoingRunMissing, Code: apicode.GoingRunNotFound}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/going-runs", Caller: routing.Caller{Kind: routing.CallerPersonalCredential}, Versions: routing.OnlyV2,
		Sight:      routing.SightOwn,
		OwnerRules: []ownerrule.Rule{store.OwnerChecksGoingRunLimits, store.OwnerRecordsGoingRunGrant},
		Going:      goingapi.Declared{LeftOut: "it is the command bar's own route"},
		Description: "Queue a command-bar run with the caller's own sign-in or personal token. A follow-up must name the caller's latest ended run in that conversation. " +
			"A follow-up with the words of the run it continues is a Continue: where that run ended with changes its person approved that did not run, " +
			"the new run's plan is those changes, read again, to be approved again, or judged by Auto-review in that mode; and where a Continue of that run was already queued, " +
			"the answer is that run, with status 200, not a new one. " +
			"mode, ask or auto_review, sets the run's approval mode; with none, the run takes the mode of the run it continues, " +
			"else the caller's saved approval mode (GET /api/v2/me/approval-mode). " +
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
