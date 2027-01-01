package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/access/persons/{email}", Caller: core.CallerRule{Kind: core.CallerPersonApproveForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI, AdminsReach: true,
		Description: "Name the person {email} on the project's list, as its owner or an administrator (DISPATCH_ADMINS), " +
			"each a full member; an administrator's agent credential writes only a project its own list names. The person " +
			"sees the project from then on, a restricted member included, once they have signed in. A person the list " +
			"names already stays as they were, and nothing is written. An email that names nobody is 400 PROJECT_ACCESS_INPUT, and a list of 500 " +
			"already is 409 ACCESS_LIST_FULL. Adding a person appends project.access_changed naming the caller. Answers the project's access.",
		Handler:   (&Server{Server: s}).putProjectAccessPerson,
		Shape:     core.RouteShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
		Scope:     core.ScopeProjectForAPI,
		ProjectOf: core.ProjectPathProjectForAPI,
		Resource:  "persons", Kind: core.KindItemForAPI, Key: "{email}",
		Refusals:    projectAccessWriteRefusals(accessListFullRefusal),
		RefusalForm: core.RefusalProblem,
		Going:       goingapi.Declared{Own: goingapi.OwnAccess, Row: "Add a person to the list of", Words: goingPersonWords, Example: "give lee@example.com access to the WEB project"},
	}
})
