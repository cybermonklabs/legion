package legion

import (
	"net/http"

	legionwire "github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/controller", Caller: routing.Caller{Kind: routing.CallerProjectController},
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon}},
		Sight:    routing.SightProjectSettings,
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
		Handler:   (&Server{Server: s}).putProjectController,
		Body:      routing.RequestBody{Kind: routing.BodyJSON, Type: core.ProjectControllerInput{}},
		Shape:     core.RouteShape{Status: http.StatusOK, Response: legionwire.ProjectControllerRecord{}},
		Scope:     routing.ScopeProject,
		ProjectOf: routing.ProjectPathProject,
		Resource:  "controller", Kind: routing.KindSingleton,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.ProjectMissingRefusal, core.ProjectInputRefusal, core.ActingSessionMismatchRefusal,
			{Condition: apicode.RoleHolderNotTheDaemon, Code: apicode.RoleHolderForbidden},
			{Condition: apicode.ControllerClearNotTheDaemonOrAPerson, Code: apicode.RoleHolderForbidden},
		},
		RefusalForm: routing.RefusalProblem,
		Going: goingapi.Declared{Own: goingapi.OwnAccess, Picks: map[string]any{"session": nil}, Row: "Clear the Legion controller of",
			Example: "clear the Legion controller of this project",
			Since:   goingapi.Since{Read: "GET /projects/{key}/controller", Members: []string{"session", "status_session"}},
			Heading: "Clear the Legion controller of {key}: its writes stop for the whole project until its daemon publishes again",
			Unfilled: map[string]string{
				"status_session": "a clear sends none, so that it takes the null of session",
				"revision":       "only the daemon sends a revision, and Dispatch ignores one that a person sends",
			}},
	}
})
