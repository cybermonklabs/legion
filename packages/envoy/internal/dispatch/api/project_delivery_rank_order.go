package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const setDeliveryRankOrderSQL = `insert into project_rank_orders as rank_setting (project_key, rank_order) values ($1, $2)
		on conflict (project_key) do update set rank_order = excluded.rank_order
		returning ` + deliveryrank.SettingColumn

const resetDeliveryRankOrderSQL = `insert into project_rank_orders as rank_setting (project_key) values ($1)
		on conflict (project_key) do update set rank_order = default
		returning ` + deliveryrank.SettingColumn

type deliveryRankOrder struct {
	Project   string               `json:"project"`
	RankOrder deliveryrank.Setting `json:"rank_order" enum:"priority_first,board_rank_alone"`
}

func (s *server) writeDeliveryRankOrder(w http.ResponseWriter, r *http.Request, actor model.Actor, requested *deliveryrank.Setting) {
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
	if requested == nil {
		err = tx.QueryRow(r.Context(), resetDeliveryRankOrderSQL, key).Scan(&setting)
	} else {
		err = tx.QueryRow(r.Context(), setDeliveryRankOrderSQL, key, *requested).Scan(&setting)
	}
	if err != nil {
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
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if changed {
		s.publish(r.Context(), event)
	}
	WriteJSON(w, http.StatusOK, deliveryRankOrder{Project: key, RankOrder: deliveryrank.Setting(setting)})
}
