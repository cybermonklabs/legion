//go:build twobuild_release_one

package main

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// releaseOneOwnerlessSubtest is the subtest each of c-rollout's tests ends with, whose
// `--- PASS: <test>/no_ownerless_comment_names_an_owned_item` line Verification counts.
const releaseOneOwnerlessSubtest = "no_ownerless_comment_names_an_owned_item"

// requireNoOwnerlessCommentNamesAnOwnedItem is the subtest no_ownerless_comment_names_an_owned_item
// that each test of c-rollout's rows whose roll is its own ends with, on that roll's database: no
// comment of no issue and no document, a direct post or a carried post to a role, whichever build
// wrote it, holds an ask_id or a reply_to naming a comment an issue or a document owns. The base's
// reply-chain reads follow those columns to an issue's, a document's or an ask's thread, so such a
// post would show there. It fails naming each such comment and what it names.
func requireNoOwnerlessCommentNamesAnOwnedItem(t *testing.T, database *store.Store) {
	t.Helper()
	t.Run(releaseOneOwnerlessSubtest, func(t *testing.T) {
		named, err := releaseOneOwnerlessNames(database)
		if err != nil {
			t.Fatalf("read each comment of no owner that names an owned item: %v", err)
		}
		for _, one := range named {
			t.Errorf("an ownerless comment names an owned item: %s", one)
		}
	})
}

// releaseOneOwnerlessReadings is that reading for a test whose rolls run in subtests, each on a
// database its subtest drops as it ends, so the test cannot read them at its own end: each roll's
// subtest records its reading as it ends (readRoll), and the test-level subtest judges them all
// once the group of rolls has ended (require).
type releaseOneOwnerlessReadings struct {
	mu    sync.Mutex
	read  int
	named []string
}

// readRoll registers, on the subtest of one roll right after its roll was made, the cleanup that
// reads the roll's database and records what it read. Cleanups run last-registered first, so it
// runs after the roll's processes, which start later, have stopped, and before the roll's own
// cleanup drops the database.
func (r *releaseOneOwnerlessReadings) readRoll(t *testing.T, database *store.Store) {
	t.Helper()
	t.Cleanup(func() {
		named, err := releaseOneOwnerlessNames(database)
		if err != nil {
			t.Errorf("read the roll's comments of no owner that name an owned item: %v", err)
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.read++
		r.named = append(r.named, named...)
	})
}

// require runs the test-level subtest no_ownerless_comment_names_an_owned_item, once the group
// subtest that ran the test's rolls has returned: it fails on each comment a roll's reading named,
// and where fewer of the test's rolls recorded a reading than it made, since a roll that skipped or
// failed before its reading read nothing.
func (r *releaseOneOwnerlessReadings) require(t *testing.T, rolls int) {
	t.Helper()
	t.Run(releaseOneOwnerlessSubtest, func(t *testing.T) {
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, one := range r.named {
			t.Errorf("an ownerless comment names an owned item: %s", one)
		}
		if r.read < rolls {
			t.Errorf("%d of the test's %d rolls recorded a reading of their comments of no owner, want each of them", r.read, rolls)
		}
	})
}

// releaseOneOwnerlessNames is each comment of no issue and no document on database that holds an
// ask_id or replies to a comment an issue or a document owns, with what it names.
func releaseOneOwnerlessNames(database *store.Store) ([]string, error) {
	rows, err := database.Pool.Query(context.Background(), `
		select concat_ws(' ', 'comment ' || c.id::text,
		       case when c.ask_id is not null then 'holds ask_id ' || c.ask_id::text end,
		       case when parent.issue_key is not null or parent.artifact_id is not null
		            then 'replies to comment ' || parent.id::text || coalesce(' of issue ' || parent.issue_key, ' of document ' || parent.artifact_id::text) end)
		from comments c
		left join comments parent on parent.id = c.reply_to
		where c.issue_key is null and c.artifact_id is null
		  and (c.ask_id is not null or parent.issue_key is not null or parent.artifact_id is not null)
		order by c.id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
