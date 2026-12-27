package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
)

func (s *server) getMergeBotGroups(w http.ResponseWriter, r *http.Request) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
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
	ctx, tx, viewer, err := s.beginItemRead(withRequestViewer(r.Context(), caller))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	groups, err := mergebotstore.NewReader(tx).DayGroups(ctx, repo, day)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	visible, err := s.readMergeBotVisibility(ctx, tx, viewer, repo, mergeBotGroupNumbers(groups))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer := mergeBotGroupsV2{Groups: make([]mergeBotGroupV2, len(groups))}
	var texts []*string
	for k, group := range groups {
		answer.Groups[k] = mergeBotGroupV2Of(visible.group(group), viewer)
		texts = append(texts, mergeBotGroupText(&answer.Groups[k])...)
	}
	if err := s.projectRelationshipText(ctx, tx, texts...); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}
