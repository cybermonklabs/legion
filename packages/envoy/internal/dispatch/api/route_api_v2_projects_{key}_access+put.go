package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/access", Caller: callerRule{Kind: callerPersonApprove},
		Sight: sightPath, AdminsReach: true,
		Description: "Change the project's visibility, its owner, or both, in one write, as its owner or an administrator " +
			"(DISPATCH_ADMINS), each a full member. An administrator's agent credential writes only a project its own list " +
			"names, whatever its visibility; any other caller who sees the project is 403 PROJECT_OWNER_REQUIRED. " +
			"visibility public shows the project to every full member, and ends a switch to private that has not ended. " +
			"visibility private hides the project at once from everyone its list does not name. `closing` stands in the answer until " +
			"nothing can still show the project. It is refused 409 PRIVATE_SWITCH_UNAVAILABLE unless DISPATCH_PRIVATE_SWITCH is on, " +
			"409 PRIVATE_SWITCH_ROW_RULES while the database's row rules are off or cannot judge each table, and 409 " +
			"PRIVATE_SWITCH_SLACK_CHANNEL, which names the channel, while another private project lists one of the project's Slack " +
			"channels. A visibility the project has already changes nothing. owner gives the project to a full member who has signed in (400 OWNER_NOT_ALLOWED otherwise). " +
			"A body that names neither is 400 PROJECT_ACCESS_INPUT. Each change appends project.access_changed naming the caller. " +
			"Answers the project's access as the write left it.",
		Handler:     s.putProjectAccess,
		GoingExempt: goingWriteProjectAccess,
		Body:        requestBody{Kind: bodyJSON, Type: projectAccessInput{}},
		Shape:       routeShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
		Scope:       scopeProject,
		ProjectOf:   projectPathProject,
		Resource:    "access", Kind: kindSingleton,
		Refusals: projectAccessWriteRefusals(accessOwnerRefusal, privateSwitchRefusal, privateRowRulesRefusal, privateSlackChannelRefusal),
	}
})
