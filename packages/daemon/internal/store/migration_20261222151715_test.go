package store

import (
	"reflect"
	"strings"
	"testing"
)

// sinksHeldReviewsVersion is the version of the migration this file tests, which adds
// sinks_held_reviews.
const sinksHeldReviewsVersion = 20261222151715

// sinksHeldReviewsRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const sinksHeldReviewsRelease = "the release that keeps a review of an issue held for its plan's unrecorded needs"

// sinksHeldReview is the keep of one review of LEGION-208 (record.KeepHeldReview).
const sinksHeldReview = `insert into sinks_held_reviews (issue, generation, review_key, entry, review, kept_at)
	values ('LEGION-208', 3, 'pull_request:review:sjawhar/legion#45:1', 0, '{"ID": 1}', now())`

// 20261222151715 adds sinks_held_reviews, where the hold of an issue for its plan's unrecorded
// needs keeps a review for the version that ends the hold: a database migrated through it takes a
// review of a recorded issue, once for its issue's generation, key and entry, and the delete of
// the issue deletes its reviews. The control is the database before the migration, where the
// same keep is refused for want of the table: a test reading a table that is there already passes
// while the migration adds nothing.
func TestTheHoldOfAPlansNeedsKeepsItsReviews(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, sinksHeldReviewsVersion-1)
	execAll(t, store, branchStartIssue)
	if _, err := store.Pool().Exec(t.Context(), sinksHeldReview); err == nil || !strings.Contains(err.Error(), "sinks_held_reviews") {
		t.Fatalf("the keep of a review before the migration = %v, want it refused for want of sinks_held_reviews", err)
	}
	if applied := migrateThrough(t, store, sinksHeldReviewsVersion); applied != 1 {
		t.Fatalf("migrate through the held reviews applied %d migrations, want this one", applied)
	}
	execAll(t, store, sinksHeldReview)
	if _, err := store.Pool().Exec(t.Context(), sinksHeldReview); err == nil || !strings.Contains(err.Error(), "sinks_held_reviews_issue_generation_review_key_entry_key") {
		t.Fatalf("the same review kept again = %v, want it refused by the table's one key of issue, generation, key and entry", err)
	}
	const kept = `select row(issue, generation, review_key, entry, review)::text from sinks_held_reviews order by id`
	if got := rowsAsText(t, store, kept); !reflect.DeepEqual(got, []string{`(LEGION-208,3,pull_request:review:sjawhar/legion#45:1,0,"{""ID"": 1}")`}) {
		t.Fatalf("the reviews kept after the migration = %v, want the one review of LEGION-208", got)
	}
	execAll(t, store, `delete from issues where key = 'LEGION-208'`)
	if got := rowsAsText(t, store, kept); len(got) != 0 {
		t.Fatalf("the reviews kept after the delete of their issue = %v, want none", got)
	}
}

// The way back of 20261222151715, the last paragraph of its header (migrations.WayBack), leaves
// the schema the release before runs: a store migrated through this migration, holding a kept
// review, and then run through its way back holds the schema of a store migrated through the
// migration before it. It runs twice with no error, and the roll forward reaches the schema the
// migration first made.
//
// The faults it catches are a header whose way back is not its last paragraph, which runs the
// header's prose as SQL; a way back with no `if exists`, which aborts its second run; and a way back
// that leaves the table or the version row standing, which the shape comparison names.
func TestTheHeldReviewsWayBackRestoresTheReleaseBefore(t *testing.T) {
	t.Parallel()
	before := emptyStore(t)
	migrateThrough(t, before, sinksHeldReviewsVersion-1)
	shapeBefore := schemaShape(t, before)

	store := emptyStore(t)
	migrateThrough(t, store, sinksHeldReviewsVersion)
	shapeAfter := schemaShape(t, store)
	execAll(t, store, branchStartIssue, sinksHeldReview)
	for pass := 1; pass <= 2; pass++ {
		execAll(t, store, wayBackOf(t, sinksHeldReviewsVersion, sinksHeldReviewsRelease))
		if got := timesRecorded(t, store, sinksHeldReviewsVersion); got != 0 {
			t.Fatalf("the version rows of the migration after way back run %d = %d, want none", pass, got)
		}
	}
	if got := schemaShape(t, store); !reflect.DeepEqual(got, shapeBefore) {
		extra, missing := shapeDiff(got, shapeBefore)
		t.Fatalf("the schema after the way back differs from the release before's: extra %q; missing %q", extra, missing)
	}
	if applied := migrateThrough(t, store, sinksHeldReviewsVersion); applied != 1 {
		t.Fatalf("the roll forward applied %d migrations; want this one", applied)
	}
	if got := schemaShape(t, store); !reflect.DeepEqual(got, shapeAfter) {
		extra, missing := shapeDiff(got, shapeAfter)
		t.Fatalf("the schema after the roll forward differs: extra %q; missing %q", extra, missing)
	}
}
