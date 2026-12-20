package store

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The hold migration adds only a marker and its index. Its way back drops the marker (and the
// index and foreign key attached to it), leaving the kept review and failure intact, then removes
// its version so a later roll-forward adds the marker again. Omitting the version-row deletion
// makes the roll-forward check fail.
func TestTheKeptReviewHoldMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	const version = 20261215015540
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	exec := func(sql string) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	read := func(query string) bool {
		t.Helper()
		var got bool
		if err := st.Pool().QueryRow(ctx, query).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	exec(`insert into kept_pull_request_facts (project,repo,number,kind,source,event_id,stream_created,stream_seq,fact,kept_at,consumer,subject,stored_at,payload)
		values ('CAPTURE','acme/widgets',42,'review','github','review',now(),1,'{}',now(),'consumer','subject',now(),'payload')`)
	exec(`insert into intake_failures (project,consumer,subject,stream_seq,stored_at,payload,first_failed_at,updated_at,deliveries)
		values ('CAPTURE','consumer','subject',2,now(),'payload',now(),now(),1)`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	exec(`update intake_failures set held_review_id = (select id from kept_pull_request_facts where event_id = 'review')`)
	if !read(`select held_review_id is not null and to_regclass('intake_failures_held_review') is not null from intake_failures`) {
		t.Fatal("the migration did not install the marker and its index")
	}
	wayBack, err := migrations.WayBack(version)
	if err != nil {
		t.Fatal(err)
	}
	exec(wayBack)
	if !read(`select not exists (select 1 from information_schema.columns where table_name = 'intake_failures' and column_name = 'held_review_id')
		and to_regclass('intake_failures_held_review') is null and not exists (select 1 from schema_version where version = 20261215015540)
		and (select count(*) = 1 from kept_pull_request_facts) and (select count(*) = 1 from intake_failures)`) {
		t.Fatal("the way back did not remove only the marker, index and version while keeping both rows")
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if !read(`select held_review_id is null and to_regclass('intake_failures_held_review') is not null from intake_failures`) {
		t.Fatal("the roll-forward did not restore the empty marker and index")
	}
}
