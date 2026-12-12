package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/projects/{key}/delivery-rank-order", Auth: authAny,
		Resource: "delivery-rank-order", Kind: kindSingleton,
		Description: "Reset the project's delivery rank order to the database column default and answer the effective setting. A changed effective setting appends a project update event. Needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
		Handler:     s.deleteDeliveryRankOrder,
		Body:        requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape:       routeShape{Status: http.StatusOK, Response: deliveryRankOrder{}},
		Scope:       scopeProject, ProjectOf: projectPathProject, OAuthScopes: settingsScope,
		OAuthAlternative: controllerRule,
		Refusals:         []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal},
	}
})

func (s *server) deleteDeliveryRankOrder(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireActor(w, r, v2Body[actorInput](r).Actor)
	if !ok {
		return
	}
	s.writeDeliveryRankOrder(w, r, actor, `insert into project_rank_orders as rank_setting (project_key) values ($1)
		on conflict (project_key) do update set rank_order = default
		returning `+deliveryrank.SettingColumn, r.PathValue("key"))
}
