package legion

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/legion/state-reads/{request}", Versions: routing.OnlyV2,
		Caller: routing.Caller{Kind: routing.CallerProjectDaemon}, Sight: routing.SightPath,
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject, ProjectScopedCallers: true,
		Description: "Upload the project's observed Legion state as one JSON snapshot of at most 64 MiB with identity content coding. " +
			"Only the project's proven Legion daemon can upload it. The request UUID must have an accepted upload slot. " +
			"Dispatch returns 204 once it stores the snapshot, or 409 STATE_STALE when the slot is already in use or expired. " +
			"An older replica may return 404 for an unknown route. The daemon can resend that request against another replica.",
		Handler: (&Server{Server: s}).putStateRead, Resource: "state-reads", Kind: routing.KindItem, Key: "{request}",
		Body:      routing.RequestBody{Kind: routing.BodyBytes, Opaque: "The raw observed Legion state JSON object for the project in the path."},
		Shape:     core.RouteShape{Status: http.StatusNoContent},
		BodyLimit: stateReadBodyLimit,
		Refusals: []apicode.Refusal{
			core.ProjectMissingRefusal,
			{Condition: apicode.RoleHolderNotTheDaemon, Code: apicode.RoleHolderForbidden},
			stateReadInputRefusal, stateReadUnavailableRefusal, core.JSONBodyInvalidRefusal,
			{Condition: apicode.JSONBodyNotJSON, Code: apicode.JSONContentType},
			{Condition: apicode.BodyTooLarge, Code: apicode.RequestTooLarge},
			{Condition: apicode.JSONBodyUnreadable, Code: apicode.RequestBodyUnreadable},
		},
		Undecoded: true, UnbufferedBody: true, NoRequestKey: true, NoWriteRecipients: true,
		NoCommand:   "program-only:legion-state-read",
		GoingExempt: "only the project's Legion daemon uploads its state snapshot",
	}
})
