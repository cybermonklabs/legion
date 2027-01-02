package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

const issueLinksSeqVersion = 20270101235627

const issueLinksSeqRelease = "the release that records the sequence of an issue's links"

func TestTheOutboxSequenceDoesNotCacheLinkTickets(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	var cacheSize int64
	err := st.Pool().QueryRow(t.Context(), `
		select cache_size from pg_catalog.pg_sequences
		where schemaname = current_schema() and sequencename = 'outbox_id_seq'`).Scan(&cacheSize)
	if err != nil {
		t.Fatalf("read the outbox sequence cache used by link tickets and free marks: %v", err)
	}
	if cacheSize != 1 {
		t.Fatalf("outbox_id_seq cache_size = %d, want 1 to order link tickets and free marks across connections", cacheSize)
	}
}

func TestTheIssueLinksSeqMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, issueLinksSeqVersion-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'LEGION-1', 'done', 2, 'todo', 'todo', 'A', 4)`,
		`insert into pull_request_links (issue, repo, number) values ('LEGION-1', 'acme/widgets', 8)`,
		`insert into processed_events (source, event_id) values ('dispatch', '42')`)
	links := func(what string) {
		t.Helper()
		if got := rowsAsText(t, st, `select issue || ' ' || repo || '#' || number from pull_request_links order by issue, repo, number`); !slices.Equal(got, []string{"LEGION-1 acme/widgets#8"}) {
			t.Fatalf("pull_request_links %s = %q, want the link the release before wrote", what, got)
		}
	}

	backExtra, backMissing, againExtra, againMissing := roundTrip(t, st, issueLinksSeqVersion, wayBackOf(t, issueLinksSeqVersion, issueLinksSeqRelease))
	if len(backExtra)+len(backMissing) != 0 {
		t.Errorf("after the way back the database holds %q it did not before, and lacks %q", backExtra, backMissing)
	}
	if len(againExtra)+len(againMissing) != 0 {
		t.Errorf("after the migration up again the database holds %q it did not after the first, and lacks %q", againExtra, againMissing)
	}
	if got := rowsAsText(t, st, `select key || ' ' || links_seq || ' ' || links_owed_seq || ' ' || last_dispatch_seq from issues order by key`); !slices.Equal(got, []string{"LEGION-1 0 0 4"}) {
		t.Fatalf("issues after the migration = %q, want the previous row with both link revisions 0 and its lifecycle revision 4", got)
	}
	links("after the migration, its way back and the migration again")
	if _, err := st.Pool().Exec(context.Background(), `update issues set links_seq = -1 where key = 'LEGION-1'`); err == nil || !strings.Contains(err.Error(), "check") {
		t.Fatalf("a negative links_seq = %v, want the column's check to refuse it", err)
	}
	if _, err := st.Pool().Exec(context.Background(), `update issues set links_owed_seq = -1 where key = 'LEGION-1'`); err == nil || !strings.Contains(err.Error(), "check") {
		t.Fatalf("a negative links_owed_seq = %v, want the column's check to refuse it", err)
	}
	execAll(t, st, `insert into processed_events (source, event_id, link_freed_seq) values ('pull-request-link-freed', 'acme/widgets#8', 42)`)
	if err := runWayBack(t, st, wayBackOf(t, issueLinksSeqVersion, issueLinksSeqRelease)); err != nil {
		t.Fatalf("run the way back with a free marker: %v", err)
	}
	if got := rowsAsText(t, st, `select source || ' ' || event_id from processed_events`); !slices.Equal(got, []string{"dispatch 42"}) {
		t.Fatalf("receipts after the way back = %q, want the Dispatch receipt preserved and the free mark removed", got)
	}
	links("after removing the free mark")
}

func TestABrokenWayBackOfTheIssueLinksSeqMigrationIsSeen(t *testing.T) {
	t.Parallel()
	extra, _ := brokenWayBack(t, issueLinksSeqVersion, issueLinksSeqRelease, "alter table issues drop column if exists links_seq;")
	if !slices.ContainsFunc(extra, func(line string) bool { return strings.HasPrefix(line, "column issues.links_seq ") }) {
		t.Fatalf("the broken way back left %q beside the database before it, want the links_seq column reported", extra)
	}
}
