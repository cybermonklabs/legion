package api

import (
	"context"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type mergeBotJournalReads interface {
	DayQueueJournal(context.Context, string, time.Time) ([]mergebot.QueueJournalEntry, error)
}

type mergeBotJournalV2 struct {
	Entries []mergeBotJournalEntryV2 `json:"entries" nullable:"false"`
}

type mergeBotJournalEntryV2 struct {
	Number      int        `json:"number"`
	Head        string     `json:"head"`
	Action      string     `json:"action" enum:"enqueue,dequeue,removed"`
	Reason      string     `json:"reason"`
	At          time.Time  `json:"at"`
	ConfirmedAt *time.Time `json:"confirmed_at"`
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
	entries, err := s.deps.MergeBot.DayQueueJournal(r.Context(), repo, day)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer := mergeBotJournalV2{Entries: make([]mergeBotJournalEntryV2, len(entries))}
	for i, entry := range entries {
		answer.Entries[i] = mergeBotJournalEntryV2{Number: entry.Number, Head: entry.Head, Action: entry.Action, Reason: entry.Reason, At: entry.At, ConfirmedAt: entry.ConfirmedAt}
	}
	WriteJSON(w, http.StatusOK, answer)
}
