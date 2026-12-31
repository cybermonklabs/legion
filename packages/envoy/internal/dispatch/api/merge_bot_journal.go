package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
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
	RefusedReason   string                   `json:"refused_reason"`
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
	return "refused_kind is the kind of the row's refusal, empty for none: " + named + "; refused_reason is the refusal's words, empty for none and where the viewer cannot see a layer's pull request."
}

func (s *server) getMergeBotJournal(w http.ResponseWriter, r *http.Request) {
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
	var numbers []int
	var stagings []uuid.UUID
	for _, a := range merges {
		stagings = append(stagings, a.Staging)
		for _, l := range a.Layers {
			numbers = append(numbers, l.Number)
		}
	}
	viewer, err := s.RequestViewer(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var ranked []mergebot.Member
	if !access.SeesEveryRow(viewer) {
		if ranked, err = s.Deps.MergeBot.StagingMembers(r.Context(), repo, stagings); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	sight, err := readMergeBotSight(r.Context(), s.Deps.Store.Pool, viewer, repo, ranked, numbers)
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
		layers, refused := make([]mergeBotJournalLayerV2, len(a.Layers)), a.Refused
		for j, l := range a.Layers {
			if sight.hidden[l.Number] {
				refused = ""
			}
			layers[j] = mergeBotJournalLayerV2{Number: l.Number, Head: l.Head, Commit: l.Commit, LandedAt: mergeBotTime(l.LandedAt)}
		}
		answer.Entries[i] = mergeBotJournalEntryV2{ID: a.ID, Staging: staging, Action: a.Action, MainBefore: a.Main, Layers: layers,
			RefusedKind: a.RefusedKind, RefusedReason: refused, IntendedAt: a.IntendedAt.UTC(), PostedAt: mergeBotTime(a.PostedAt),
			ConfirmedAt: mergeBotTime(a.ConfirmedAt), RefusedAt: mergeBotTime(a.RefusedAt), FailurePostedAt: mergeBotTime(a.FailurePostedAt)}
		if query.DrainIDs && a.Action == mergebot.MergeDrained {
			answer.Entries[i].DrainID = a.DrainID
		}
	}
	core.WriteJSON(w, http.StatusOK, answer)
}
