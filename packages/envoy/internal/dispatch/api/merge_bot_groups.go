package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
)

func (s *server) getMergeBotGroups(w http.ResponseWriter, r *http.Request) {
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
	ctx, tx, viewer, err := s.BeginItemRead(core.WithRequestViewer(r.Context(), caller))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	open, err := s.readMergeBotRepositoryVisible(ctx, tx, viewer, repo)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !open {
		core.WriteJSON(w, http.StatusOK, mergeBotGroupsV2{Groups: []mergeBotGroupV2{}})
		return
	}
	groups, err := mergebotstore.NewReader(tx).DayGroups(ctx, repo, day)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := mergeBotGroupsV2{Groups: make([]mergeBotGroupV2, len(groups))}
	var texts []*string
	for k, group := range groups {
		answer.Groups[k] = mergeBotGroupV2Of(group, viewer)
		texts = append(texts, mergeBotGroupText(&answer.Groups[k])...)
	}
	if err := s.ProjectRelationshipText(ctx, tx, texts, nil); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}
