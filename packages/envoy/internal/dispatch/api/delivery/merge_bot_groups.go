package delivery

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) getMergeBotGroups(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if s.Deps.MergeBot == nil {
		core.WriteError(w, r, apicode.FeatureOff, "this Dispatch holds no merge bot records")
		return
	}
	repo, day, ok := parseMergeBotDay(w, r)
	if !ok {
		return
	}
	if refused := mergeBotDayNotKept(day, s.Clock().Now()); refused != nil {
		s.WriteHandlerError(w, r, refused)
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	viewer, err := s.ViewerAt(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	groups, err := s.Deps.MergeBot.DayGroups(r.Context(), repo, day)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	sight, err := readMergeBotSight(r.Context(), pool, viewer, repo, mergeBotGroupPulls(groups), nil)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, mergeBotGroupsV2{Groups: mergeBotGroupRows(groups, sight)})
}

func mergeBotGroupRows(groups []mergebot.Group, sight mergeBotSight) []mergeBotGroupV2 {
	rows := make([]mergeBotGroupV2, len(groups))
	for k, group := range groups {
		rows[k] = mergeBotGroupV2Of(group, sight)
	}
	return rows
}
