package api

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type mergeBotJournalReads interface {
	DayMergeJournal(context.Context, string, time.Time) ([]mergebot.MergeAction, error)
}

type mergeBotJournalV2 struct {
	Entries []mergeBotJournalEntryV2 `json:"entries" nullable:"false"`
}

// mergeBotJournalEntryV2 is one row of the bot's merge journal: one unit of the staging whose
// tested tree it lands, a pull request or a GitHub stack's unit, with its layers bottom first; or a
// drained row, which names no staging and no layer. action is the last step the row records.
// main_before is the commit main stood at when the bot read it before posting merge-bot success on
// the unit's heads. intended_at is when the bot wrote the row, before that post; posted_at when the
// success went out; confirmed_at when every layer's merge was confirmed. refused_reason is GitHub's
// refusal of the merge, its failure of a stack merge, or, as "merged outside the landing: …", why a
// merge the bot found is not its own (mergebot's Bot.settleMerges).
type mergeBotJournalEntryV2 struct {
	Staging       string                   `json:"staging"`
	Action        string                   `json:"action"`
	MainBefore    string                   `json:"main_before"`
	Layers        []mergeBotJournalLayerV2 `json:"layers" nullable:"false"`
	RefusedReason string                   `json:"refused_reason"`
	IntendedAt    time.Time                `json:"intended_at"`
	PostedAt      *time.Time               `json:"posted_at"`
	ConfirmedAt   *time.Time               `json:"confirmed_at"`
}

// mergeBotJournalLayerV2 is one layer of a journalled unit: the pull request at the head its
// staging tested, and the squash commit its merge made on the base branch, "" while it has not
// merged.
type mergeBotJournalLayerV2 struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
	Commit string `json:"commit"`
}

func (s *server) getMergeBotJournal(w http.ResponseWriter, r *http.Request) {
	if _, _, err := s.optionalActor(r); err != nil {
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
	merges, err := s.deps.MergeBot.DayMergeJournal(r.Context(), repo, day)
	if err != nil {
		s.writeHandlerError(w, r, err)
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
			layers[j] = mergeBotJournalLayerV2{Number: l.Number, Head: l.Head, Commit: l.Commit}
		}
		answer.Entries[i] = mergeBotJournalEntryV2{Staging: staging, Action: a.Action, MainBefore: a.Main, Layers: layers,
			RefusedReason: a.Refused, IntendedAt: a.IntendedAt.UTC(), PostedAt: mergeBotTime(a.PostedAt), ConfirmedAt: mergeBotTime(a.ConfirmedAt)}
	}
	WriteJSON(w, http.StatusOK, answer)
}
