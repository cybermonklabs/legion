package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// getMergeBotGroups answers GET /api/v2/merge-bot/groups: the groups the merge bot recorded for
// the repository at the merge window's passes of the UTC day, oldest first (mergebot.Store's
// DayGroups), each as the caller's viewer may see it (mergeBotGroupV2Of), and an empty list for a
// day with none. A Dispatch with no merge bot records (Deps.MergeBot nil) answers 404 FEATURE_OFF.
// It writes nothing.
func (s *server) getMergeBotGroups(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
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
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	viewer, err := access.Resolve(r.Context(), pool, caller)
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
