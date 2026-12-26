package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
)

type mergeBotJournalReads interface {
	DayMergeJournal(context.Context, string, time.Time) ([]mergebot.MergeAction, error)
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
	return "refused_kind is the kind of the row's refusal, empty for none: " + named + "; refused_reason is the refusal's words, empty for none."
}

func (s *server) getMergeBotJournal(w http.ResponseWriter, r *http.Request) {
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
	merges, err := mergebotstore.NewReader(tx).DayMergeJournal(ctx, repo, day)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var numbers []int
	for _, merge := range merges {
		for _, layer := range merge.Layers {
			numbers = append(numbers, layer.Number)
		}
	}
	visible, err := s.readMergeBotVisibility(ctx, tx, viewer, repo, numbers)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer := mergeBotJournalV2{Entries: make([]mergeBotJournalEntryV2, 0, len(merges))}
	for _, a := range merges {
		staging := ""
		if a.Staging != uuid.Nil {
			staging = a.Staging.String()
		}
		layers := make([]mergeBotJournalLayerV2, 0, len(a.Layers))
		for _, l := range a.Layers {
			if visible.sees(l.Number) {
				layers = append(layers, mergeBotJournalLayerV2{Number: l.Number, Head: l.Head, Commit: l.Commit, LandedAt: mergeBotTime(l.LandedAt)})
			}
		}
		if len(layers) != len(a.Layers) {
			a.Refused = ""
		}
		answer.Entries = append(answer.Entries, mergeBotJournalEntryV2{ID: a.ID, Staging: staging, Action: a.Action, MainBefore: a.Main, Layers: layers,
			RefusedKind: a.RefusedKind, RefusedReason: a.Refused, IntendedAt: a.IntendedAt.UTC(), PostedAt: mergeBotTime(a.PostedAt),
			ConfirmedAt: mergeBotTime(a.ConfirmedAt), RefusedAt: mergeBotTime(a.RefusedAt), FailurePostedAt: mergeBotTime(a.FailurePostedAt)})
	}
	texts := make([]*string, 0, len(answer.Entries))
	for i := range answer.Entries {
		texts = append(texts, &answer.Entries[i].RefusedReason)
	}
	if err := s.projectRelationshipText(ctx, tx, texts...); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}
