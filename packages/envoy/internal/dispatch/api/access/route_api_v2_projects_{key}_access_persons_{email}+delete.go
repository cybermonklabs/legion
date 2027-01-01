package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/projects/{key}/access/persons/{email}", Caller: routing.Caller{Kind: routing.CallerPersonApprove}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, AdminsReach: true,
		OwnerRules: []ownerrule.Rule{store.OwnerRecordsReachedProjects},
		Description: "Take the person {email} off the project's list, as its owner or an administrator (DISPATCH_ADMINS), " +
			"each a full member; an administrator's agent credential writes only a project its own list names. " +
			"A person the list does not name leaves it as it was. Taking off a restricted member owes the revocation of " +
			"their machine logins, which commits with the removal; while an approval of theirs is being relayed to the " +
			"secrets broker the removal is 409 MACHINE_LOGIN_APPROVAL_IN_FLIGHT and changes nothing. Appends " +
			"project.access_changed naming the caller, and answers the project's access.",
		Handler:   (&Server{Server: s}).deleteProjectAccessPerson,
		Shape:     core.RouteShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
		Scope:     routing.ScopeProject,
		ProjectOf: routing.ProjectPathProject,
		Resource:  "persons", Kind: routing.KindItem, Key: "{email}",
		Refusals:    projectAccessWriteRefusals(approvalInFlightRefusal),
		RefusalForm: routing.RefusalProblem,
		Going:       goingapi.Declared{Own: goingapi.OwnAccess, Row: "Take a person off the list of", Words: goingPersonWords, Example: "take sam@example.com off the people who may see WEB"},
	}
})
