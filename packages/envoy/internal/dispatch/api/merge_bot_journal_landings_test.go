package api

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
)

// GET /api/v2/merge-bot/journal answers, for each layer of a row, landed_at, when the bot recorded
// that layer landed (null for a layer that did not merge), and lists the row on the UTC day each of
// its layers landed, though no other time of the row names that day: a reader of a day's merges
// needs no read of the days around it.
func TestMergeBotJournalAnswersWhenEachLayerLandedAndListsTheRowThatDay(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	seedPeople(t, db, "alice")
	bot := mergebotstore.New(db.Pool)
	staging := landingStaging(t, db)
	// The rows are written two days back and confirmed or failed today, so only the landings
	// name yesterday: #5 merged alone, and of the stack #6 and #7 only #6 merged.
	alone := intendMerge(t, bot, staging, 5)
	stack, err := bot.IntendMerge(t.Context(), journalRepo, staging, []mergebot.Member{{Number: 6, Head: "head-6"}, {Number: 7, Head: "head-7"}}, "main-1")
	if err != nil {
		t.Fatalf("journal the stack's merge: %v", err)
	}
	writtenDaysAgo(t, db, alone)
	writtenDaysAgo(t, db, stack)
	yesterday := databaseClock(t, db).UTC().Add(-24 * time.Hour).Truncate(24 * time.Hour)
	fiveLanded, sixLanded := yesterday.Add(time.Hour), yesterday.Add(2*time.Hour)
	if err := bot.ConfirmMerge(t.Context(), alone, []mergebot.MergeLayer{{Number: 5, Head: "head-5", Commit: "squash-5", LandedAt: fiveLanded}}, true); err != nil {
		t.Fatalf("confirm #5's merge: %v", err)
	}
	if err := bot.PostedFailure(t.Context(), stack, []mergebot.MergeLayer{{Number: 6, Head: "head-6", Commit: "squash-6", LandedAt: sixLanded}, {Number: 7, Head: "head-7"}}); err != nil {
		t.Fatalf("record the stack's failure: %v", err)
	}
	for number, want := range map[int][]any{5: {fiveLanded.Format(time.RFC3339)}, 6: {sixLanded.Format(time.RFC3339), nil}} {
		entry := journalEntry(t, handler, staging, number, yesterday, yesterday)
		layers, _ := entry["layers"].([]any)
		if len(layers) != len(want) {
			t.Fatalf("the entry of #%d has layers %v, want %d", number, layers, len(want))
		}
		for i, layer := range layers {
			if got := layer.(map[string]any)["landed_at"]; got != want[i] {
				t.Errorf("layer %d of the entry of #%d answers landed_at %#v, want %#v: %v", i, number, got, want[i], entry)
			}
		}
	}
}
