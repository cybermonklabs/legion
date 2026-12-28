package store

import (
	"slices"
	"strings"
	"testing"
)

// keptFactsRemovedVersion drops the kept facts of unrecorded pull requests, their hold on an intake
// failure, the recording point of each pull request and the lock of a pull request's number.
const keptFactsRemovedVersion = 20261228130158

const keptFactsRemovedRelease = "the release that keeps no fact of an unrecorded pull request"

func TestTheKeptFactsRemovalKeepsEachIntakeFailureAndItsWayBackMakesTheObjectsAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, keptFactsRemovedVersion-1)
	execAll(t, st,
		`insert into kept_pull_request_facts (project,repo,number,kind,source,event_id,stream_created,stream_seq,fact,kept_at,consumer,subject,stored_at,payload)
			values ('CAPTURE','acme/widgets',42,'review','github','review',now(),1,'{}',now(),'consumer','subject',now(),'payload')`,
		`insert into intake_failures (project,consumer,subject,stream_seq,stored_at,payload,first_failed_at,updated_at,deliveries,held_review_id)
			values ('CAPTURE','consumer','subject',2,now(),'payload',now(),now(),1,(select id from kept_pull_request_facts where event_id = 'review'))`)
	read := func(query string) bool {
		t.Helper()
		var got bool
		if err := st.Pool().QueryRow(ctx, query).Scan(&got); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return got
	}
	const objects = `(select count(*) from information_schema.columns where table_schema = current_schema()
			and (table_name, column_name) in (('intake_failures', 'held_review_id'), ('pull_requests', 'recorded_stream_created'),
				('pull_requests', 'recorded_stream_seq')))
		+ (to_regclass('kept_pull_request_facts') is not null)::int + (to_regclass('kept_pull_request_facts_pull') is not null)::int
		+ (to_regclass('kept_pull_request_facts_age') is not null)::int + (to_regclass('intake_failures_held_review') is not null)::int
		+ (to_regprocedure('legion_take_pull_request_keys(int[])') is not null)::int`
	const failureKept = `(select count(*) = 1 from intake_failures where project = 'CAPTURE' and consumer = 'consumer' and stream_seq = 2)`
	if !read(`select ` + objects + ` = 8`) {
		t.Fatal("before the migration the store lacks one of the eight objects it drops: this test would pass on a store that never had them")
	}
	if applied := migrateThrough(t, st, keptFactsRemovedVersion); applied != 1 {
		t.Fatalf("the migration up applied %d migrations, want %d alone", applied, keptFactsRemovedVersion)
	}
	if !read(`select ` + objects + ` = 0 and ` + failureKept) {
		t.Fatal("after the migration the store still holds a kept-facts object, or lost the intake failure the kept review held")
	}
	execAll(t, st, wayBackOf(t, keptFactsRemovedVersion, keptFactsRemovedRelease))
	if !read(`select ` + objects + ` = 8 and ` + failureKept + ` and (select count(*) = 0 from kept_pull_request_facts)
		and (select held_review_id is null from intake_failures where stream_seq = 2)
		and not exists (select 1 from schema_version where version = ` + "20261228130158" + `)`) {
		t.Fatal("the way back did not make the eight objects again, empty, with the intake failure kept and the version row gone")
	}
	if applied := migrateThrough(t, st, keptFactsRemovedVersion); applied != 1 {
		t.Fatalf("the migration up again applied %d migrations, want %d alone", applied, keptFactsRemovedVersion)
	}
	if !read(`select ` + objects + ` = 0 and ` + failureKept) {
		t.Fatal("after the migration up again the store holds a kept-facts object, or lost the intake failure")
	}
}

func TestTheKeptFactsRemovalRoundTripSeesAWayBackThatLeavesOutTheHoldIndex(t *testing.T) {
	t.Parallel()
	_, missing := brokenWayBack(t, keptFactsRemovedVersion, keptFactsRemovedRelease,
		"create index if not exists intake_failures_held_review on intake_failures (held_review_id) where held_review_id is not null;")
	if !slices.ContainsFunc(missing, func(line string) bool { return strings.HasPrefix(line, "index intake_failures_held_review ") }) {
		t.Fatalf("the broken way back left the database lacking %q of the one before it, want the hold index reported", missing)
	}
}
