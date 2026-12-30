package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/access", Caller: callerRule{Kind: callerPersonApprove},
		Sight: sightPath, AdminsReach: true,
		Description: "Change the project's visibility, its owner, or both, in one write, as its owner or an administrator " +
			"(DISPATCH_ADMINS), each a full member. An administrator's agent credential writes only a project its own list " +
			"names, whatever its visibility; any other caller who sees the project is 403 PROJECT_OWNER_REQUIRED. " +
			"visibility public shows the project to every full member. visibility private is refused 409 " +
			"PRIVATE_SWITCH_UNAVAILABLE in this release, before the write takes any lock or changes the project: a later release makes a project " +
			"private. owner gives the project to a full member who has signed in (400 OWNER_NOT_ALLOWED otherwise). " +
			"A body that names neither is 400 PROJECT_ACCESS_INPUT. Each change appends project.access_changed naming the caller. " +
			"Answers the project's access as the write left it.",
		Handler:     s.putProjectAccess,
		GoingExempt: goingWriteProjectAccess,
		Body:        requestBody{Kind: bodyJSON, Type: projectAccessInput{}},
		Shape:       routeShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
		Scope:       scopeProject,
		ProjectOf:   projectPathProject,
		Resource:    "access", Kind: kindSingleton,
		Refusals: projectAccessWriteRefusals(accessOwnerRefusal, privateSwitchRefusal),
		Going:    goingapi.Declared{Own: goingapi.OwnAccess},
	}
})
