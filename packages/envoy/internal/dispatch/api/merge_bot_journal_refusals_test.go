package api

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
)

// The journal route's document lists as refused_kind's values "" and each of mergebot's refusal
// kinds, the values the journal holds, and its description names each kind of mergebot.Refusals
// with its meaning, so a kind the table gains is described with no edit of the route.
func TestMergeBotJournalDocumentsEachRefusalKind(t *testing.T) {
	t.Parallel()
	field, found := reflect.TypeFor[mergeBotJournalEntryV2]().FieldByName("RefusedKind")
	if !found {
		t.Fatal("the journal entry has no RefusedKind")
	}
	if got, want := field.Tag.Get("enum"), strings.Join(append([]string{""}, mergebot.RefusalKinds...), ","); got != want {
		t.Errorf("refused_kind's enum tag is %q, want %q", got, want)
	}
	const name = "GET /api/v2/merge-bot/journal"
	var description string
	for _, route := range (&server{}).routes() {
		if route.Method+" "+route.Pattern == name {
			description = route.Description
		}
	}
	if description == "" {
		t.Fatalf("no route %s, so this check reads nothing", name)
	}
	for _, refusal := range mergebot.Refusals {
		if strings.TrimSpace(refusal.Meaning) == "" {
			t.Errorf("mergebot.Refusals gives %s no meaning", refusal.Kind)
		}
		if named := refusal.Kind + " (" + refusal.Meaning + ")"; !strings.Contains(description, named) {
			t.Errorf("%s's description does not name %q: %s", name, named, description)
		}
	}
}

// GET /api/v2/merge-bot/journal answers a refused row's refused_kind, the kind the bot recorded its
// refusal as, and refused_at, when it recorded it, and lists the row on that day too. A row no
// refusal stopped answers refused_kind "" and null for refused_at and failure_posted_at.
func TestMergeBotJournalAnswersARefusalsKindAndWhenItWasRecorded(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	seedPeople(t, db, "alice")
	bot := mergebotstore.New(db.Pool)
	staging := landingStaging(t, db)
	// #5's row is written the day it is refused; #6's two days before, so no time of its write
	// names the day: the row is on it as a row open at its start; #7's is not refused.
	today, earlier := intendMerge(t, bot, staging, 5), intendMerge(t, bot, staging, 6)
	writtenDaysAgo(t, db, earlier)
	before := databaseClock(t, db)
	intendMerge(t, bot, staging, 7)
	refusals := map[int]struct {
		id           int64
		kind, reason string
	}{
		5: {today, mergebot.RefusedByGitHub, "Pull Request is not mergeable"},
		6: {earlier, mergebot.RefusedMergedOutside, "merged outside the landing: #6's merge squash-6 is not one commit on main-1"},
	}
	for number, refusal := range refusals {
		if err := bot.RefuseMerge(t.Context(), refusal.id, refusal.kind, refusal.reason); err != nil {
			t.Fatalf("refuse the merge of #%d: %v", number, err)
		}
	}
	after := databaseClock(t, db)
	for number, refusal := range refusals {
		entry := journalEntry(t, handler, staging, number, before, after)
		if entry["refused_kind"] != refusal.kind || entry["refused_reason"] != refusal.reason {
			t.Fatalf("the entry of #%d answers refused_kind %#v and refused_reason %#v, want %q and %q", number, entry["refused_kind"], entry["refused_reason"], refusal.kind, refusal.reason)
		}
		entryTime(t, entry, "refused_at", before, after)
	}
	open := journalEntry(t, handler, staging, 7, before, after)
	for key, want := range map[string]any{"refused_kind": "", "refused_reason": "", "refused_at": nil, "failure_posted_at": nil} {
		if got, held := open[key]; !held || got != want {
			t.Errorf("the entry of #7, which no refusal stopped, answers %s %#v (present %t), want %#v", key, got, held, want)
		}
	}
}
