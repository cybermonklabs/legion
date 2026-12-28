package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func (s *server) getMergeBotGroups(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	if s.deps.MergeBot == nil {
		writeError(w, r, apicode.FeatureOff, "this Dispatch holds no merge bot records")
		return
	}
	repo, day, ok := parseMergeBotDay(w, r)
	if !ok {
		return
	}
	if !mergeBotKeepsDay(w, r, day, s.clock().Now()) {
		return
	}
	if _, err := s.readyPool(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	viewer, err := s.viewerAt(r.Context(), caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	groups, err := s.deps.MergeBot.DayGroups(r.Context(), repo, day)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer := mergeBotGroupsV2{Groups: make([]mergeBotGroupV2, len(groups))}
	for k, group := range groups {
		answer.Groups[k] = mergeBotGroupV2Of(group, viewer)
	}
	WriteJSON(w, http.StatusOK, answer)
}
