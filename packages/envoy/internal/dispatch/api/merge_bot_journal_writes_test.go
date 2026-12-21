package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// journalRepo is the repository of the journal rows the bot's own writes make below.
const journalRepo = "acme/widgets"

// landingStaging writes a staging of journalRepo that passed and whose landing is in flight, with
// members #5, #6 and #7 at head-5, head-6 and head-7, so the bot's journal takes a merge of each.
func landingStaging(t *testing.T, db *store.Store) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	seedExec(t, db, "landing staging", `insert into merge_bot_stagings
 (repo,id,group_id,base_sha,members,sha,tree,commits,verdict)
 values ($1,$2,$3,'base','[{"number":5,"head":"head-5"},{"number":6,"head":"head-6"},{"number":7,"head":"head-7"}]','staging-sha','tree','[]','passed')`,
		journalRepo, id, uuid.Must(uuid.NewV7()))
	return id
}

// intendMerge journals the bot's merge of member number of staging, as the landing does before it
// posts merge-bot success on the member's head, and answers the row's id.
func intendMerge(t *testing.T, bot *mergebotstore.Store, staging uuid.UUID, number int) int64 {
	t.Helper()
	id, err := bot.IntendMerge(t.Context(), journalRepo, staging, []mergebot.Member{{Number: number, Head: fmt.Sprintf("head-%d", number)}}, "main-1")
	if err != nil {
		t.Fatalf("journal the merge of #%d: %v", number, err)
	}
	return id
}

// writtenDaysAgo moves the write of journal row id two days back, so no time the row held before
// names the day the test reads.
func writtenDaysAgo(t *testing.T, db *store.Store, id int64) {
	t.Helper()
	seedExec(t, db, "an earlier write", `update merge_bot_merges set intended_at=intended_at - interval '2 days' where id=$1`, id)
}

// journalEntry is the journal route's entry of staging's row whose bottom layer is number, read on
// each UTC day from that of before to that of after, the clock readings around the write the test
// looks for: the row must be in that day's answer.
func journalEntry(t *testing.T, handler http.Handler, staging uuid.UUID, number int, before, after time.Time) map[string]any {
	t.Helper()
	days := []string{before.UTC().Format(time.DateOnly)}
	if last := after.UTC().Format(time.DateOnly); last != days[0] {
		days = append(days, last)
	}
	for _, day := range days {
		if entry := dayEntry(t, handler, day, staging, number); entry != nil {
			return entry
		}
	}
	t.Fatalf("the journal of %v answers no entry of #%d", days, number)
	return nil
}

// dayEntry is the journal route's entry, on UTC day day, of staging's row whose bottom layer is
// number, or nil where that day's answer holds none.
func dayEntry(t *testing.T, handler http.Handler, day string, staging uuid.UUID, number int) map[string]any {
	t.Helper()
	for _, entry := range dayEntries(t, handler, day) {
		layers, _ := entry["layers"].([]any)
		if entry["staging"] != staging.String() || len(layers) == 0 {
			continue
		}
		if bottom, _ := layers[0].(map[string]any); bottom["number"] == json.Number(strconv.Itoa(number)) {
			return entry
		}
	}
	return nil
}

// dayEntries is every entry of the journal route's answer for journalRepo on UTC day day.
func dayEntries(t *testing.T, handler http.Handler, day string) []map[string]any {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/journal?repo="+journalRepo+"&day="+day, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("journal of %s = %d %s", day, response.Code, response.Body.String())
	}
	var answer struct {
		Entries []map[string]any `json:"entries"`
	}
	decoder := json.NewDecoder(bytes.NewReader(response.Body.Bytes()))
	decoder.UseNumber()
	if err := decoder.Decode(&answer); err != nil {
		t.Fatal(err)
	}
	return answer.Entries
}

// entryTime is the time entry answers as key, which must lie from before to after.
func entryTime(t *testing.T, entry map[string]any, key string, before, after time.Time) time.Time {
	t.Helper()
	text, ok := entry[key].(string)
	if !ok {
		t.Fatalf("the entry answers %s as %#v, want a time: %v", key, entry[key], entry)
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("the entry's %s %q: %v", key, text, err)
	}
	if at.Before(before) || at.After(after) {
		t.Fatalf("the entry's %s is %s, want a time from %s to %s, around the write", key, at, before, after)
	}
	return at
}

// GET /api/v2/merge-bot/journal answers each row's id, the id the bot's journal gave the row when it
// wrote it, so a reader names a row by its id rather than by its whole text.
func TestMergeBotJournalAnswersEachRowsID(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	seedPeople(t, db, "alice")
	bot := mergebotstore.New(db.Pool)
	staging := landingStaging(t, db)
	before := databaseClock(t, db)
	first, second := intendMerge(t, bot, staging, 5), intendMerge(t, bot, staging, 6)
	after := databaseClock(t, db)
	for number, id := range map[int]int64{5: first, 6: second} {
		entry := journalEntry(t, handler, staging, number, before, after)
		if got := entry["id"]; got != json.Number(strconv.FormatInt(id, 10)) {
			t.Errorf("the entry of #%d answers id %#v, want %d, the id the journal wrote it with: %v", number, got, id, entry)
		}
	}
}

// GET /api/v2/merge-bot/journal answers failure_posted_at, when the bot recorded the merge-bot
// failure it posted on the row's heads that did not merge, and lists the row on that day too.
func TestMergeBotJournalAnswersWhenARowsFailureWentOut(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	seedPeople(t, db, "alice")
	bot := mergebotstore.New(db.Pool)
	staging := landingStaging(t, db)
	// #5's row is written the day its failure goes out; #6's two days before, so no time of its
	// write names the day: the row is on it as a row open at its start.
	today, earlier := intendMerge(t, bot, staging, 5), intendMerge(t, bot, staging, 6)
	writtenDaysAgo(t, db, earlier)
	before := databaseClock(t, db)
	for number, id := range map[int]int64{5: today, 6: earlier} {
		if err := bot.PostedFailure(t.Context(), id, []mergebot.MergeLayer{{Number: number, Head: fmt.Sprintf("head-%d", number)}}); err != nil {
			t.Fatalf("record #%d's failure posted: %v", number, err)
		}
	}
	after := databaseClock(t, db)
	for _, number := range []int{5, 6} {
		entry := journalEntry(t, handler, staging, number, before, after)
		if entry["action"] != mergebot.MergeFailurePosted {
			t.Fatalf("the entry of #%d is %v, want %s", number, entry["action"], mergebot.MergeFailurePosted)
		}
		entryTime(t, entry, "failure_posted_at", before, after)
	}
}
