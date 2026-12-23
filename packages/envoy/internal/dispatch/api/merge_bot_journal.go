package api

import (
	"context"
	"net/http"
	"strings"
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
// drained row, which names no staging and no layer. id is the row's id in the journal. action is
// the last step the row records. main_before is the commit main stood at when the bot read it
// before posting merge-bot success on the unit's heads. intended_at is when the bot wrote the row,
// before that post; posted_at when the success went out; confirmed_at when every layer's merge was
// confirmed. refused_kind is the kind of the row's refusal, one of mergebot.Refusals, which says
// what each kind means, or "" for none, and refused_reason its words. refused_at is when the bot
// first recorded the refusal, and failure_posted_at when it first recorded merge-bot failure
// posted on each head that did not merge; each is null where the row records none, and on a row
// that a release before them refused or failed, also once this release records the same refusal
// again.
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

// mergeBotJournalLayerV2 is one layer of a journalled unit: the pull request at the head its
// staging tested, the squash commit its merge made on the base branch, and landed_at, when it
// merged: GitHub's merged_at, or the committer date of the squash commit the bot's own merge call
// made, which GitHub sets when it makes that commit, up to a second before the pull request's
// merged_at. The commit is "" and landed_at null until the bot records the layer's merge, as it
// confirms the row or posts its failure, also for a layer GitHub already merged; landed_at is also
// null where the layer did not merge or a release before it confirmed it.
type mergeBotJournalLayerV2 struct {
	Number   int        `json:"number"`
	Head     string     `json:"head"`
	Commit   string     `json:"commit"`
	LandedAt *time.Time `json:"landed_at"`
}

// mergeBotRefusedKindSentence is the journal route's sentence on refused_kind and refused_reason,
// which names each kind of mergebot.Refusals with its meaning.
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
			layers[j] = mergeBotJournalLayerV2{Number: l.Number, Head: l.Head, Commit: l.Commit, LandedAt: mergeBotTime(l.LandedAt)}
		}
		answer.Entries[i] = mergeBotJournalEntryV2{ID: a.ID, Staging: staging, Action: a.Action, MainBefore: a.Main, Layers: layers,
			RefusedKind: a.RefusedKind, RefusedReason: a.Refused, IntendedAt: a.IntendedAt.UTC(), PostedAt: mergeBotTime(a.PostedAt),
			ConfirmedAt: mergeBotTime(a.ConfirmedAt), RefusedAt: mergeBotTime(a.RefusedAt), FailurePostedAt: mergeBotTime(a.FailurePostedAt)}
	}
	WriteJSON(w, http.StatusOK, answer)
}
