package api

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
)

// A refusal and a failure post the bot records again keep the time it first recorded them, which
// GET /api/v2/merge-bot/journal answers as refused_at and failure_posted_at.
func TestMergeBotJournalKeepsTheFirstTimeOfARepeatedRefusalAndFailure(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	seedPeople(t, db, "alice")
	bot := mergebotstore.New(db.Pool)
	staging := landingStaging(t, db)
	id := intendMerge(t, bot, staging, 5)
	before := databaseClock(t, db)
	refuse := func() {
		t.Helper()
		if err := bot.RefuseMerge(t.Context(), id, mergebot.RefusedByGitHub, "Pull Request is not mergeable"); err != nil {
			t.Fatalf("refuse the merge of #5: %v", err)
		}
	}
	fail := func() {
		t.Helper()
		if err := bot.PostedFailure(t.Context(), id, []mergebot.MergeLayer{{Number: 5, Head: "head-5"}}); err != nil {
			t.Fatalf("record #5's failure posted: %v", err)
		}
	}
	refuse()
	fail()
	first := journalEntry(t, handler, staging, 5, before, databaseClock(t, db))
	refused, failed := entryTime(t, first, "refused_at", before, databaseClock(t, db)), entryTime(t, first, "failure_posted_at", before, databaseClock(t, db))
	// Each write once the database's clock is past both times would stamp a later one.
	awaitDatabasePast(t, db, failed)
	refuse()
	fail()
	again := journalEntry(t, handler, staging, 5, before, databaseClock(t, db))
	for key, want := range map[string]time.Time{"refused_at": refused, "failure_posted_at": failed} {
		if got := entryTime(t, again, key, before, databaseClock(t, db)); !got.Equal(want) {
			t.Errorf("after the repeated write the entry answers %s %s, want the first, %s", key, got, want)
		}
	}
}

// A refusal must name its kind: the bot refuses to record one of kind "", which the journal's
// check admits only for a row no refusal stopped, and the row keeps no refusal.
func TestMergeBotJournalRefusesToRecordARefusalWithNoKind(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	seedPeople(t, db, "alice")
	bot := mergebotstore.New(db.Pool)
	staging := landingStaging(t, db)
	id := intendMerge(t, bot, staging, 5)
	if err := bot.RefuseMerge(t.Context(), id, "", "Pull Request is not mergeable"); err == nil {
		t.Error("a refusal of kind \"\" was recorded")
	}
	entry := journalEntry(t, handler, staging, 5, databaseClock(t, db), databaseClock(t, db))
	if entry["refused_reason"] != "" || entry["refused_at"] != nil {
		t.Fatalf("the entry answers refused_reason %#v and refused_at %#v, want no refusal", entry["refused_reason"], entry["refused_at"])
	}
}

// A refusal that the release before refused_kind recorded, its words and no kind, takes its kind
// when the bot records the same refusal again, and keeps the null refused_at that release left:
// the bot did not see when that release refused it. A refusal of another kind, or with other
// words, is refused and changes nothing.
func TestMergeBotJournalTakesTheKindOfARefusalAnEarlierReleaseRecorded(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	seedPeople(t, db, "alice")
	bot := mergebotstore.New(db.Pool)
	staging := landingStaging(t, db)
	id := intendMerge(t, bot, staging, 5)
	const reason = "Pull Request is not mergeable"
	// The release before wrote a refusal as `set refused_reason=$2` alone.
	seedExec(t, db, "the earlier release's refusal", `update merge_bot_merges set refused_reason=$2 where id=$1`, id, reason)
	if err := bot.RefuseMerge(t.Context(), id, mergebot.RefusedByGitHub, reason); err != nil {
		t.Fatalf("record the earlier release's refusal again: %v", err)
	}
	for _, other := range []struct{ kind, reason string }{
		{mergebot.RefusedStackMergeFailed, reason},
		{mergebot.RefusedByGitHub, "Head branch was modified. Review and try the merge again."},
	} {
		if err := bot.RefuseMerge(t.Context(), id, other.kind, other.reason); err == nil {
			t.Errorf("a refusal of kind %s with the words %q on a row refused as %s was recorded", other.kind, other.reason, mergebot.RefusedByGitHub)
		}
	}
	entry := journalEntry(t, handler, staging, 5, databaseClock(t, db), databaseClock(t, db))
	if entry["refused_kind"] != mergebot.RefusedByGitHub || entry["refused_reason"] != reason {
		t.Fatalf("the entry answers refused_kind %#v and refused_reason %#v, want %q and %q", entry["refused_kind"], entry["refused_reason"], mergebot.RefusedByGitHub, reason)
	}
	if got, held := entry["refused_at"]; !held || got != nil {
		t.Fatalf("the entry answers refused_at %#v (present %t), want null: the earlier release recorded no time", got, held)
	}
}
