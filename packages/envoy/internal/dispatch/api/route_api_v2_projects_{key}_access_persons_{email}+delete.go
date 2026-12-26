package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerManagesProjectAccess},
		Method:     http.MethodDelete, Pattern: "/projects/{key}/access/persons/{email}", Auth: authAny,
		Sight: sightPath, AdminsReach: true,
		Description: "Take the person {email} off the project's list, as its owner or an administrator (DISPATCH_ADMINS), " +
			"each a full member; an administrator's agent credential writes only a project its own list names. " +
			"A person the list does not name leaves it as it was. Taking off a restricted member owes the revocation of " +
			"their machine logins, which commits with the removal; while an approval of theirs is being relayed to the " +
			"secrets broker the removal is 409 MACHINE_LOGIN_APPROVAL_IN_FLIGHT and changes nothing. Appends " +
			"project.access_changed naming the caller, and answers the project's access.",
		Handler:     s.deleteProjectAccessPerson,
		Shape:       routeShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
		Scope:       scopeProject,
		ProjectOf:   projectPathProject,
		OAuthScopes: v2SettlesScope,
		Resource:    "persons", Kind: kindItem, Key: "{email}",
		Refusals: projectAccessWriteRefusals(approvalInFlightRefusal),
	}
})
