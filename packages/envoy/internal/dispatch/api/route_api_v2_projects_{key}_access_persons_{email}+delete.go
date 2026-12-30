package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/projects/{key}/access/persons/{email}", Caller: callerRule{Kind: callerPersonApprove},
		Sight: sightPath, AdminsReach: true,
		Description: "Take the person {email} off the project's list, as its owner or an administrator (DISPATCH_ADMINS), " +
			"each a full member; an administrator's agent credential writes only a project its own list names. " +
			"A person the list does not name leaves it as it was. Taking off a restricted member owes the revocation of " +
			"their machine logins, which commits with the removal; while an approval of theirs is being relayed to the " +
			"secrets broker the removal is 409 MACHINE_LOGIN_APPROVAL_IN_FLIGHT and changes nothing. Appends " +
			"project.access_changed naming the caller, and answers the project's access.",
		Handler:     s.deleteProjectAccessPerson,
		GoingExempt: goingWriteProjectAccess,
		Shape:       routeShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
		Scope:       scopeProject,
		ProjectOf:   projectPathProject,
		Resource:    "persons", Kind: kindItem, Key: "{email}",
		Refusals: projectAccessWriteRefusals(approvalInFlightRefusal),
		Going:    goingapi.Declared{Own: goingapi.OwnAccess},
	}
})
