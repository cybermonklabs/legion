package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type mergeBotJournalQuery struct {
	mergeBotDayQuery
	DrainIDs bool `query:"drain_ids"`
}

type mergeBotJournalV2 struct {
	Entries []mergeBotJournalEntryV2 `json:"entries" nullable:"false"`
}

type mergeBotJournalEntryV2 struct {
	ID              int64                    `json:"id"`
	Staging         string                   `json:"staging"`
	Action          string                   `json:"action"`
	MainBefore      string                   `json:"main_before"`
	Layers          []mergeBotJournalLayerV2 `json:"layers" nullable:"false"`
	RefusedKind     string                   `json:"refused_kind" enum:",github_refused,stack_merge_failed,merged_outside_landing"`
	RefusedReason   string                   `json:"refused_reason" description:"The refusal's words, or empty for none. Always empty for a reader who does not see every project, since no record says which pull requests they name."`
	IntendedAt      time.Time                `json:"intended_at"`
	PostedAt        *time.Time               `json:"posted_at"`
	ConfirmedAt     *time.Time               `json:"confirmed_at"`
	RefusedAt       *time.Time               `json:"refused_at"`
	FailurePostedAt *time.Time               `json:"failure_posted_at"`
	DrainID         string                   `json:"drain_id,omitempty"`
}

type mergeBotJournalLayerV2 struct {
	Number   int        `json:"number"`
	Head     string     `json:"head"`
	Commit   string     `json:"commit"`
	LandedAt *time.Time `json:"landed_at"`
}

func mergeBotRefusedKindSentence() string {
	kinds := make([]string, len(mergebot.Refusals))
	for i, refusal := range mergebot.Refusals {
		kinds[i] = refusal.Kind + " (" + refusal.Meaning + ")"
	}
	named := kinds[len(kinds)-1]
	if len(kinds) > 1 {
		named = strings.Join(kinds[:len(kinds)-1], ", ") + " or " + named
	}
	return "refused_kind is the kind of the row's refusal, empty for none: " + named + "; refused_reason is the refusal's words, empty for none, and always empty for a caller who does not see every project."
}

func (s *server) getMergeBotJournal(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if s.Deps.MergeBot == nil {
		core.WriteError(w, r, apicode.FeatureOff, "this Dispatch holds no merge bot records")
		return
	}
	query := core.V2Query[mergeBotJournalQuery](r)
	repo, day, ok := parseMergeBotDayQuery(w, r, query.mergeBotDayQuery)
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
		core.WriteJSON(w, http.StatusOK, mergeBotJournalV2{Entries: []mergeBotJournalEntryV2{}})
		return
	}
	merges, err := mergebotstore.NewReader(tx).DayMergeJournal(ctx, repo, day)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := mergeBotJournalV2{Entries: make([]mergeBotJournalEntryV2, len(merges))}
	for i, a := range merges {
		staging := ""
		if a.Staging != uuid.Nil {
			staging = a.Staging.String()
		}
		layers := make([]mergeBotJournalLayerV2, len(a.Layers))
		for j, l := range a.Layers {
			layers[j] = mergeBotJournalLayerV2{Number: l.Number, Head: l.Head, Commit: l.Commit, LandedAt: mergeBotTime(l.LandedAt)}
		}
		answer.Entries[i] = mergeBotJournalEntryV2{ID: a.ID, Staging: staging, Action: a.Action, MainBefore: a.Main, Layers: layers,
			RefusedKind: a.RefusedKind, RefusedReason: mergeBotRefusedReason(a, viewer), IntendedAt: a.IntendedAt.UTC(), PostedAt: mergeBotTime(a.PostedAt),
			ConfirmedAt: mergeBotTime(a.ConfirmedAt), RefusedAt: mergeBotTime(a.RefusedAt), FailurePostedAt: mergeBotTime(a.FailurePostedAt)}
		if query.DrainIDs && a.Action == mergebot.MergeDrained {
			answer.Entries[i].DrainID = a.DrainID
		}
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func mergeBotRefusedReason(merge mergebot.MergeAction, viewer model.Viewer) string {
	if !viewer.All && !viewer.EveryProject {
		// The words can be GitHub's own, and no record says which pull requests they name.
		return ""
	}
	return merge.Refused
}
