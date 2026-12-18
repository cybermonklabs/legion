package api

import (
	"context"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type mergeBotJournalReads interface {
	DayMergeJournal(context.Context, string, time.Time) ([]mergebot.MergeAction, error)
}

type mergeBotJournalV2 struct {
	Entries []mergeBotJournalEntryV2 `json:"entries" nullable:"false"`
}

// mergeBotJournalEntryV2 is one merge of the bot's journal: the staging whose tested tree it
// lands, the member at its tested head, the commit it made on the base branch ("" until
// confirmed), the top layer of the stack merge it rode in (0 for a pull request merged alone),
// GitHub's refusal, when the bot journalled it (before posting merge-bot on the head), when the
// merge was confirmed, and when merge-bot went back to failure on a head that did not merge.
type mergeBotJournalEntryV2 struct {
	Staging     string     `json:"staging"`
	Number      int        `json:"number"`
	Head        string     `json:"head"`
	Commit      string     `json:"commit"`
	StackTop    int        `json:"stack_top"`
	Failure     string     `json:"failure"`
	At          time.Time  `json:"at"`
	ConfirmedAt *time.Time `json:"confirmed_at"`
	RevokedAt   *time.Time `json:"revoked_at"`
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
		answer.Entries[i] = mergeBotJournalEntryV2{Staging: a.Staging.String(), Number: a.Number, Head: a.Head, Commit: a.Commit, StackTop: a.Top,
			Failure: a.Failure, At: a.IntendedAt.UTC(), ConfirmedAt: mergeBotTime(a.ConfirmedAt), RevokedAt: mergeBotTime(a.RevokedAt)}
	}
	WriteJSON(w, http.StatusOK, answer)
}
