package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/delivery-rank-order", Auth: authAny,
		Resource: "delivery-rank-order", Kind: kindSingleton,
		Description: "Set the project's delivery rank order to priority_first or board_rank_alone. A missing setting reads priority_first. The project update event carries the new value. A missing or invalid rank_order is refused with 400 INVALID_BODY; a value of the wrong JSON type is refused with 400 INVALID_JSON. Needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
		Handler:     s.putDeliveryRankOrder,
		Body:        requestBody{Kind: bodyJSON, Type: deliveryRankOrderInput{}},
		Shape:       routeShape{Status: http.StatusOK, Response: deliveryRankOrder{}},
		Scope:       scopeProject, ProjectOf: projectPathProject, OAuthScopes: settingsScope,
		OAuthAlternative: controllerRule,
		Refusals:         []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, {Condition: apicode.SettingValueInvalid, Code: apicode.InvalidBody}},
	}
})

type deliveryRankOrderInput struct {
	RankOrder string       `json:"rank_order" required:"true" enum:"priority_first,board_rank_alone"`
	Actor     *model.Actor `json:"actor"`
}

func (s *server) putDeliveryRankOrder(w http.ResponseWriter, r *http.Request) {
	input := v2Body[deliveryRankOrderInput](r)
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	setting, err := deliveryrank.ParseSetting(input.RankOrder)
	if err != nil {
		writeError(w, r, apicode.InvalidBody, "rank_order must be priority_first or board_rank_alone")
		return
	}
	s.writeDeliveryRankOrder(w, r, actor, &setting)
}

