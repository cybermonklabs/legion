package api

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// movedDaysAgo moves every time journal row id holds two days back.
func movedDaysAgo(t *testing.T, db *store.Store, id int64) {
	t.Helper()
	seedExec(t, db, "an earlier row", `update merge_bot_merges set intended_at=intended_at - interval '2 days',posted_at=posted_at - interval '2 days',
		confirmed_at=confirmed_at - interval '2 days',failure_posted_at=failure_posted_at - interval '2 days' where id=$1`, id)
}

// GET /api/v2/merge-bot/journal lists a row on each UTC day it is open at that day's start, its
// merge neither confirmed nor its failure posted, though no time of the row names that day: a
// stack merge GitHub runs on a day after the bot stopped its landing (landing.stop leaves the row
// for a later sweep) is in that day's answer, with no landing time yet, so a reader of that one day
// finds the row the merge belongs to. A row settled before the day's start is not in its answer,
// also one whose failure a release before failure_posted_at posted, and nor is a drained row.
func TestMergeBotJournalListsARowOnEachDayItIsOpen(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	seedPeople(t, db, "alice")
	bot := mergebotstore.New(db.Pool)
	// Two days back the bot posted the failure of #5 of a staging that then ended; then, in the
	// next staging, it confirmed #5's merge, and posted success on the stack #6 and #7 and asked
	// GitHub to merge it, and stopped there.
	failed := landingStaging(t, db)
	failure, err := bot.IntendMerge(t.Context(), journalRepo, failed, []mergebot.Member{{Number: 5, Head: "head-5"}}, "main-1")
	if err != nil {
		t.Fatalf("journal the earlier staging's merge of #5: %v", err)
	}
	if err := bot.PostedFailure(t.Context(), failure, []mergebot.MergeLayer{{Number: 5, Head: "head-5"}}); err != nil {
		t.Fatalf("record the failure of the earlier staging's #5: %v", err)
	}
	// A release before failure_posted_at posted the failure of #6 of that staging two days back,
	// and recorded no time of it.
	seedExec(t, db, "an earlier release's failure", `insert into merge_bot_merges(repo,staging,action,main_before,intended_at,refused_reason,layers)
		values ($1,$2,'failure_posted','main-1',clock_timestamp() - interval '2 days','Pull Request is not mergeable','[{"number":6,"head":"head-6","commit":""}]')`, journalRepo, failed)
	seedExec(t, db, "the earlier staging's end", `update merge_bot_stagings set ended_at=clock_timestamp() where id=$1`, failed)
	staging := landingStaging(t, db)
	now := databaseClock(t, db)
	confirmed := intendMerge(t, bot, staging, 5)
	if err := bot.ConfirmMerge(t.Context(), confirmed, []mergebot.MergeLayer{{Number: 5, Head: "head-5", Commit: "squash-5", LandedAt: now.Add(-48 * time.Hour)}}, true); err != nil {
		t.Fatalf("confirm #5's merge: %v", err)
	}
	stack, err := bot.IntendMerge(t.Context(), journalRepo, staging, []mergebot.Member{{Number: 6, Head: "head-6"}, {Number: 7, Head: "head-7"}}, "main-1")
	if err != nil {
		t.Fatalf("journal the stack's merge: %v", err)
	}
	if err := bot.PostedSuccess(t.Context(), stack); err != nil {
		t.Fatalf("record the stack's success posted: %v", err)
	}
	if err := bot.RecordStackMerge(t.Context(), stack, "request-6"); err != nil {
		t.Fatalf("record the stack's merge request: %v", err)
	}
	// Drain wrote its row two days back too: a row with no staging, no unit's, and open on no day.
	if err := bot.JournalDrained(t.Context(), journalRepo); err != nil {
		t.Fatalf("journal the drain: %v", err)
	}
	seedExec(t, db, "an earlier drain", `update merge_bot_merges set intended_at=intended_at - interval '2 days' where repo=$1 and action='drained'`, journalRepo)
	for _, id := range []int64{stack, confirmed, failure} {
		movedDaysAgo(t, db, id)
	}
	// Three more rows of the staging, each holding one bound of the open-row rule: #8 written
	// today and still open; #9 written two days back and confirmed today; #10 written two days
	// back, its failure posted today. #9 landed today, so only the rule can name yesterday.
	seedExec(t, db, "rows at the rule's bounds", `insert into merge_bot_merges(repo,staging,action,main_before,intended_at,posted_at,confirmed_at,failure_posted_at,layers) values
		($1,$2,'merge','main-1',clock_timestamp(),null,null,null,'[{"number":8,"head":"head-8","commit":""}]'),
		($1,$2,'success_posted','main-1',clock_timestamp() - interval '2 days',clock_timestamp() - interval '2 days',clock_timestamp(),null,
			jsonb_build_array(jsonb_build_object('number',9,'head','head-9','commit','squash-9','landed_at',clock_timestamp()))),
		($1,$2,'failure_posted','main-1',clock_timestamp() - interval '2 days',null,null,clock_timestamp(),'[{"number":10,"head":"head-10","commit":""}]')`, journalRepo, staging)
	yesterday, today := now.Add(-24*time.Hour).Format(time.DateOnly), now.Format(time.DateOnly)
	for _, day := range []string{yesterday, today} {
		open := dayEntry(t, handler, day, staging, 6)
		if open == nil {
			t.Fatalf("the journal of %s, a day the stack's row is open at its start, answers no entry of it", day)
		}
		layers, _ := open["layers"].([]any)
		if open["action"] != mergebot.MergeSuccessPosted || open["confirmed_at"] != nil || len(layers) != 2 {
			t.Fatalf("the journal of %s answers the stack's row as %v, want it open with two layers", day, open)
		}
		for i, layer := range layers {
			if got := layer.(map[string]any)["landed_at"]; got != nil {
				t.Errorf("layer %d of the open stack's row answers landed_at %#v on %s, want null: the bot recorded no merge", i, got, day)
			}
		}
	}
	if entry := dayEntry(t, handler, yesterday, staging, 5); entry != nil {
		t.Errorf("the journal of %s answers #5's row, confirmed two days back: %v", yesterday, entry)
	}
	if entry := dayEntry(t, handler, yesterday, failed, 5); entry != nil {
		t.Errorf("the journal of %s answers the other staging's #5, failed two days back: %v", yesterday, entry)
	}
	if entry := dayEntry(t, handler, yesterday, failed, 6); entry != nil {
		t.Errorf("the journal of %s answers the other staging's #6, whose failure a release before failure_posted_at posted two days back: %v", yesterday, entry)
	}
	for _, entry := range dayEntries(t, handler, yesterday) {
		if entry["action"] == mergebot.MergeDrained {
			t.Errorf("the journal of %s answers the drained row written two days back: %v", yesterday, entry)
		}
	}
	if entry := dayEntry(t, handler, yesterday, staging, 8); entry != nil {
		t.Errorf("the journal of %s answers #8's row, written today: %v", yesterday, entry)
	}
	if dayEntry(t, handler, yesterday, staging, 9) == nil {
		t.Errorf("the journal of %s answers no entry of #9's row, written two days back and confirmed today: open at the day's start", yesterday)
	}
	if dayEntry(t, handler, yesterday, staging, 10) == nil {
		t.Errorf("the journal of %s answers no entry of #10's row, written two days back, its failure posted today: open at the day's start", yesterday)
	}
}

// GET /api/v2/merge-bot/journal answers, for each layer of a row, landed_at, when the bot recorded
// that layer landed (null for a layer that did not merge), and lists the row on the UTC day each of
// its layers landed, though no other time of the row names that day and the row was not open at its
// start, as for a merge the bot found done and journalled after GitHub made it: a reader of a day's
// merges needs no read of the days around it.
func TestMergeBotJournalAnswersWhenEachLayerLandedAndListsTheRowThatDay(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	seedPeople(t, db, "alice")
	bot := mergebotstore.New(db.Pool)
	staging := landingStaging(t, db)
	// The rows are written, and confirmed or failed, today, after their layers landed yesterday:
	// #5 merged alone, and of the stack #6 and #7 only #6 merged.
	alone := intendMerge(t, bot, staging, 5)
	stack, err := bot.IntendMerge(t.Context(), journalRepo, staging, []mergebot.Member{{Number: 6, Head: "head-6"}, {Number: 7, Head: "head-7"}}, "main-1")
	if err != nil {
		t.Fatalf("journal the stack's merge: %v", err)
	}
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
	// Rows written and confirmed today whose layer landed two days back (#11) or today (#12) are
	// not in yesterday's answer: only a landing on the day itself names it.
	seedExec(t, db, "rows landed on other days", `insert into merge_bot_merges(repo,staging,action,main_before,intended_at,confirmed_at,layers) values
		($1,$2,'found_done','main-1',clock_timestamp(),clock_timestamp(),jsonb_build_array(jsonb_build_object('number',11,'head','head-11','commit','squash-11','landed_at',clock_timestamp() - interval '2 days'))),
		($1,$2,'found_done','main-1',clock_timestamp(),clock_timestamp(),jsonb_build_array(jsonb_build_object('number',12,'head','head-12','commit','squash-12','landed_at',clock_timestamp())))`, journalRepo, staging)
	for _, number := range []int{11, 12} {
		if entry := dayEntry(t, handler, yesterday.Format(time.DateOnly), staging, number); entry != nil {
			t.Errorf("the journal of %s answers #%d's row, which landed on another day: %v", yesterday.Format(time.DateOnly), number, entry)
		}
	}
}

func TestMergeBotJournalListsAndDatesLostStackWatches(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	seedPeople(t, db, "alice")
	bot := mergebotstore.New(db.Pool)
	staging := landingStaging(t, db)
	layers := []mergebot.MergeLayer{{Number: 6, Head: "head-6"}, {Number: 7, Head: "head-7"}}
	id, err := bot.IntendMerge(t.Context(), journalRepo, staging, []mergebot.Member{{Number: 6, Head: "head-6"}, {Number: 7, Head: "head-7"}}, "main-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := bot.PostedSuccess(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	before := databaseClock(t, db)
	if err := bot.StartStackWatch(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if err := bot.SaveStackWatch(t.Context(), id, layers, []bool{true, false}, false); err != nil {
		t.Fatal(err)
	}
	after := databaseClock(t, db)
	entry := journalEntry(t, handler, staging, 6, before, after)
	entryTime(t, entry, "request_lost_at", before, after)
	answers := entry["layers"].([]any)
	entryTime(t, answers[0].(map[string]any), "watch_ended_at", before, after)
	if got := answers[1].(map[string]any)["watch_ended_at"]; got != nil {
		t.Fatalf("open layer's watch ended at %#v", got)
	}

	yesterday := before.UTC().Truncate(24 * time.Hour).Add(-24 * time.Hour)
	start, lowerEnd, upperEnd := yesterday.Add(-time.Hour), yesterday.Add(time.Hour), yesterday.Add(2*time.Hour)
	seedExec(t, db, "completed historical watch", `update merge_bot_merges set intended_at=$2,posted_at=$2,
		layers=jsonb_build_array(
			jsonb_build_object('number',6,'head','head-6','commit','','watch_started_at',$2::timestamptz,'watch_ended_at',$3::timestamptz),
			jsonb_build_object('number',7,'head','head-7','commit','','watch_started_at',$2::timestamptz,'watch_ended_at',$4::timestamptz))
		where id=$1`, id, start, lowerEnd, upperEnd)
	if entry := dayEntry(t, handler, yesterday.Format(time.DateOnly), staging, 6); entry == nil {
		t.Fatal("the day on which the watch ended omitted its row")
	}
	if entry := dayEntry(t, handler, yesterday.Add(24*time.Hour).Format(time.DateOnly), staging, 6); entry != nil {
		t.Fatalf("the day after every watch ended included its row: %v", entry)
	}
}
