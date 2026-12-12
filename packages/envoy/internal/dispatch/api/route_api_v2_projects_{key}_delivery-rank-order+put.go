package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

type deliveryRankOrder struct {
	Project   string               `json:"project"`
	RankOrder deliveryrank.Setting `json:"rank_order" enum:"priority_first,board_rank_alone"`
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
	key := r.PathValue("key")
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if err := store.LockOwner(r.Context(), tx, store.ProjectOwner(key)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	project, err := s.loadProject(r.Context(), tx, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tag, err := tx.Exec(r.Context(), `insert into project_rank_orders as rank_setting (project_key, rank_order) values ($1, $2)
		on conflict (project_key) do update set rank_order = excluded.rank_order
		where rank_setting.rank_order is distinct from excluded.rank_order`, key, setting)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if tag.RowsAffected() > 0 {
		changed := project.RankOrder != string(setting)
		var event model.Event
		if changed {
			project.RankOrder = string(setting)
			event, err = s.appendEvent(r.Context(), tx, projectOwner(key).event("project.updated", actor, project))
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		if err := tx.Commit(r.Context()); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if changed {
			s.publish(r.Context(), event)
		}
	}
	WriteJSON(w, http.StatusOK, deliveryRankOrder{Project: key, RankOrder: setting})
}
