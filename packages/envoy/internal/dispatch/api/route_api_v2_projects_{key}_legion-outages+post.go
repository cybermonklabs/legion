package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/projects/{key}/legion-outages", Auth: authAny, Versions: onlyV2,
		Resource: "legion-outages", Kind: kindComputation,
		Description: "Join or end the project's Legion outage. Only its own proven daemon may call this route. The server chooses the outage's assignee and issue; each effect is idempotent.",
		Handler:     s.postLegionOutage,
		Body:        requestBody{Kind: bodyJSON, Type: legionOutageInput{}},
		Shape:       routeShape{Status: http.StatusOK, Response: legionOutageRecord{}},
		Scope:       scopeProject, ProjectOf: projectPathProject, ProjectScopedCallers: true,
		Replay:    replayKeptOrRecovered(s, s.replayOutage),
		NoCommand: "The Legion daemon writes this operation from its durable outbox.",
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, projectMissingRefusal, projectInputRefusal,
			{Condition: apicode.RoleHolderNotTheDaemon, Code: apicode.RoleHolderForbidden},
		},
	}
})
