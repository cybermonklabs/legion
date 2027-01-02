package delivery

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type mergeBotJournalQuery struct {
	mergeBotDayQuery
	DrainIDs bool `query:"drain_ids"`
}

type mergeBotJournalV2 struct {
	Entries []mergeBotJournalEntryV2 `json:"entries" nullable:"false"`
}

func (s *Server) getMergeBotJournal(w http.ResponseWriter, r *http.Request) {
	if s.Deps.MergeBot == nil {
		core.WriteError(w, r, apicode.FeatureOff, "this Dispatch holds no merge bot records")
		return
	}
	query := core.V2Query[mergeBotJournalQuery](r)
	repo, day, ok := parseMergeBotDayQuery(w, r, query.mergeBotDayQuery)
	if !ok {
		return
	}
	merges, err := s.Deps.MergeBot.DayMergeJournal(r.Context(), repo, day)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	viewer, err := s.RequestViewer(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	stagings := make([]uuid.UUID, len(merges))
	for i, merge := range merges {
		stagings[i] = merge.Staging
	}
	ranked, err := readMergeBotStagingMembers(r.Context(), s.Deps.MergeBot, viewer, repo, stagings)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	sight, err := readMergeBotJournalSight(r.Context(), s.Deps.Store.Pool, viewer, repo, merges, ranked)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, mergeBotJournalV2{Entries: mergeBotJournalRows(merges, sight, query.DrainIDs)})
}

func mergeBotJournalRows(merges []mergebot.MergeAction, sight mergeBotSight, drainIDs bool) []mergeBotJournalEntryV2 {
	entries := make([]mergeBotJournalEntryV2, len(merges))
	for i, a := range merges {
		staging := ""
		if a.Staging != uuid.Nil {
			staging = a.Staging.String()
		}
		layers := make([]mergeBotJournalLayerV2, len(a.Layers))
		for j, l := range a.Layers {
			layers[j] = mergeBotJournalLayerV2{Number: l.Number, Head: l.Head, Commit: l.Commit, LandedAt: mergeBotTime(l.LandedAt)}
		}
		entries[i] = mergeBotJournalEntryV2{ID: a.ID, Staging: staging, Action: a.Action, MainBefore: a.Main, Layers: layers,
			RefusedKind: a.RefusedKind, RefusedReason: sight.refusal(a), IntendedAt: a.IntendedAt.UTC(), PostedAt: mergeBotTime(a.PostedAt),
			ConfirmedAt: mergeBotTime(a.ConfirmedAt), RefusedAt: mergeBotTime(a.RefusedAt), FailurePostedAt: mergeBotTime(a.FailurePostedAt)}
		if drainIDs && a.Action == mergebot.MergeDrained {
			entries[i].DrainID = a.DrainID
		}
	}
	return entries
}
