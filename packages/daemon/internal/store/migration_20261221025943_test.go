package store

import (
	"slices"
	"strings"
	"testing"
)

// processedEventsSourceAgeVersion is 20261221025943_processed_events_source_age.up.sql.
const processedEventsSourceAgeVersion = 20261221025943

// processedEventsSourceAgeIndex is the index 20261221025943 adds, as schemaShape reads it, up to its
// definition's schema-qualified table name.
const processedEventsSourceAgeIndex = "index processed_events_source_age CREATE INDEX processed_events_source_age ON "

// 20261221025943 indexes processed_events by source and processed_at, which the prune of the
// published notice keys (KeepPublishedNoticeKey) reads as a range. On a database migrated to just
// below it, with processed events of two sources, the migration adds that index alone; its way back
// and the migration again leave the schema, the versions recorded, the triggers and every row as
// they stood before the first application and after it (roundTrip). The control is the way back
// without its drop of the index, which the comparison must report.
func TestTheProcessedEventsSourceAgeIndexGoesUpBackAndUpAgain(t *testing.T) {
	t.Parallel()
	const release = "the release before the published notice keys' index"
	t.Run("round trip", func(t *testing.T) {
		t.Parallel()
		store := emptyStore(t)
		migrateThrough(t, store, processedEventsSourceAgeVersion-1)
		if _, err := store.Pool().Exec(t.Context(), `insert into processed_events (source, event_id, processed_at) values
			('outbox-notice-published', 'legion-outbox:1:1796011200000000', now() - interval '73 hours'),
			('outbox-notice-published', 'legion-outbox:2:1796011200000001', now()),
			('api', 'handoff:LEGION-1:1', now() - interval '10 days')`); err != nil {
			t.Fatalf("seed processed events: %v", err)
		}
		before := schemaShape(t, store)
		backExtra, backMissing, againExtra, againMissing := roundTrip(t, store, processedEventsSourceAgeVersion,
			wayBackOf(t, processedEventsSourceAgeVersion, release))
		added, removed := shapeDiff(schemaShape(t, store), before)
		if len(added) != 2 || !slices.ContainsFunc(added, func(line string) bool {
			return strings.HasPrefix(line, processedEventsSourceAgeIndex) && strings.HasSuffix(line, ".processed_events USING btree (source, processed_at)")
		}) || !slices.Contains(added, "version 20261221025943") || len(removed) != 0 {
			t.Fatalf("the migration added %q and removed %q, want the index on processed_events (source, processed_at) and its version alone", added, removed)
		}
		if len(backExtra)+len(backMissing) != 0 {
			t.Errorf("after the way back the database holds %q it did not before, and lacks %q", backExtra, backMissing)
		}
		if len(againExtra)+len(againMissing) != 0 {
			t.Errorf("after the migration up again the database holds %q it did not after the first, and lacks %q", againExtra, againMissing)
		}
	})
	t.Run("control: a way back that leaves the index standing", func(t *testing.T) {
		t.Parallel()
		extra, _ := brokenWayBack(t, processedEventsSourceAgeVersion, release, "drop index if exists processed_events_source_age;")
		if !slices.ContainsFunc(extra, func(line string) bool { return strings.HasPrefix(line, processedEventsSourceAgeIndex) }) {
			t.Fatalf("the broken way back left %q beside the database before it, want the index reported", extra)
		}
	})
}
