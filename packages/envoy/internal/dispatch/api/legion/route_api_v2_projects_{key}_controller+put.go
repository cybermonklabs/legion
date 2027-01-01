package legion

import (
	"net/http"

	legionwire "github.com/cybermonklabs/legion/packages/envoy/dispatchwire/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/controller", Caller: core.CallerRule{Kind: core.CallerProjectControllerForAPI},
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon}},
		Sight:    core.SightProjectSettingsForAPI,
		Description: "Publish a Legion controller with status_session for status writes and session for P0 writes and its own project's settings writes. " +
			"Both fields accept null; two non-null values must name the same session. If status_session is omitted, it takes the value of session. " +
			"Only this project's daemon, with its own broker credential naming the project and holding legion-status, may publish either non-null binding. " +
			"The daemon must send a nonnegative integer revision. Revision 0 is valid only with both bindings null. " +
			"A missing or invalid daemon revision, or an invalid binding, is 400 INVALID_PROJECT. Session is required. " +
			"A person who is not a limited member may clear both bindings with session: null and an omitted or null status_session. Dispatch ignores a revision a person sends. " +
			"Any other caller that may write the project but is not authorized to publish or clear its controller receives 403 ROLE_HOLDER_FORBIDDEN. " +
			"The response gives both current bindings, the last time session changed (written_at), and the highest accepted daemon revision. " +
			"A lower revision or different bindings at the same revision return 200 with the current record and change nothing. " +
			"At the same revision, only the same daemon intent can restore the bindings after a manual clear. " +
			"A change to session also appends a quiet project.controller_changed event.",
		Handler:     (&Server{Server: s}).putProjectController,
		GoingExempt: "publishing needs the project's proven daemon, and the bar must not propose a clear either",
		Body:        core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: core.ProjectControllerInput{}},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: legionwire.ProjectControllerRecord{}},
		Scope:       core.ScopeProjectForAPI,
		ProjectOf:   core.ProjectPathProjectForAPI,
		Resource:    "controller", Kind: core.KindSingletonForAPI,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.ProjectMissingRefusal, core.ProjectInputRefusal, core.ActingSessionMismatchRefusal,
			{Condition: apicode.RoleHolderNotTheDaemon, Code: apicode.RoleHolderForbidden},
			{Condition: apicode.ControllerClearNotTheDaemonOrAPerson, Code: apicode.RoleHolderForbidden},
		},
		RefusalForm: core.RefusalProblem,
	}
})
