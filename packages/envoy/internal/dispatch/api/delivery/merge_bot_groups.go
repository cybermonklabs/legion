package delivery

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	if _, err := s.ReadyPool(); err != nil {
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
	answer := mergeBotGroupsV2{Groups: make([]mergeBotGroupV2, len(groups))}
	for k, group := range groups {
		answer.Groups[k] = mergeBotGroupV2Of(group, viewer)
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}
