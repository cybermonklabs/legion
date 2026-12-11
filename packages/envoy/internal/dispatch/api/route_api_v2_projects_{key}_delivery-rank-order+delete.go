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
	var setting string
	if err := tx.QueryRow(r.Context(), `insert into project_rank_orders as rank_setting (project_key) values ($1)
		on conflict (project_key) do update set rank_order = default
		returning `+deliveryrank.SettingColumn, key).Scan(&setting); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	changed := project.RankOrder != setting
	var event model.Event
	if changed {
		project.RankOrder = setting
		event, err = s.appendEvent(r.Context(), tx, projectOwner(key).event("project.updated", actor, project))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if err := commitSettingsWrite(r.Context(), tx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if changed {
		s.publish(r.Context(), event)
	}
	WriteJSON(w, http.StatusOK, deliveryRankOrder{Project: key, RankOrder: deliveryrank.Setting(setting)})
}
