package store

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// forwardMergeReadVersion is the version of the migration this file tests, which inserts the outbox
// kind forward_merge_read into outbox_kinds.
const forwardMergeReadVersion = 20261207035212

// forwardMergeReadRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const forwardMergeReadRelease = "the release that records the read of a head pushed in merging"

// 20261207035212 inserts the outbox kind forward_merge_read into outbox_kinds, so the outbox takes
// a row of it, which the foreign key refused before the migration (23503). Its way back, the
// migration's header's last paragraph as docs/rollbacks/20261207035212_forward_merge_read.md
// carries it, is run for LEGION on a connection of its own over a store that holds, on LEGION's
// issues and on OTHER's: a queued forward_merge_read row each, and a queued merge_queue_read row; a
// merge forward that holds a read alone and names no head, one that holds an ask with a read beside
// it, and one that holds an ask alone. It deletes LEGION's forward_merge_read row and keeps every
// other row, empties LEGION's merge forward that held the read alone, takes the read off LEGION's
// ask and leaves the ask, leaves OTHER's pull requests as they were, keeps the kind's row of
// outbox_kinds, which another project's daemon can still write, and deletes the migration's
// version row. The rollback file says each statement runs again with no error, so the block runs a
// second time and must leave the store as the first run left it. The roll forward applies the
// migration again.
func TestTheForwardMergeReadMigrationAddsItsKindAndItsWayBackTakesOutOneProjectsReads(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, forwardMergeReadVersion-1)
	if err := queueRowOfKind(store, "forward_merge_read"); !refusedForItsKind(err) {
		t.Fatalf("queueing a forward_merge_read row before the migration = %v, want the foreign key to refuse it (23503)", err)
	}
	migrateThrough(t, store, forwardMergeReadVersion)

	read := &record.ForwardRead{OldHead: "a0", Head: "b0"}
	ask := record.MergeForward{Head: "a0", Base: "main", Role: claim.RoleMerger, Phase: phase.Merging, Why: record.ConflictMergeNext,
		AskedAt: time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC), Landed: "b0"}
	beside := ask
	beside.Read = read
	held := map[string]*record.MergeForward{}
	for _, project := range []string{"LEGION", "OTHER"} {
		held[project+"-1"], held[project+"-2"], held[project+"-3"] = &record.MergeForward{Read: read}, &beside, &ask
	}
	if err := Transact(context.Background(), store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		for _, key := range slices.Sorted(maps.Keys(held)) {
			if err := records.PutIssue(ctx, tx, record.Issue{Key: key, Project: strings.Split(key, "-")[0], Tree: key, Repo: "acme/widgets",
				GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: key, Phase: phase.Merging, Generation: 1, Status: "retro", Rank: "U",
				LastDispatchSeq: 1}); err != nil {
				return err
			}
			if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets", Number: 42,
				Branch: "legion/" + key, HeadSHA: "b0", Failing: []string{}, MergeForward: held[key]}); err != nil {
				return err
			}
		}
		for _, payload := range []struct {
			issue   string
			payload record.OutboxPayload
		}{
			{"LEGION-1", record.ForwardMergeRead{Number: 42, OldHead: "a0", Head: "b0"}},
			{"OTHER-1", record.ForwardMergeRead{Number: 42, OldHead: "a0", Head: "b0"}},
			{"LEGION-1", record.MergeQueueRead{Number: 42, Head: "b0"}},
		} {
			row, err := record.NewOutboxRow(payload.issue, payload.payload, time.Now().UTC())
			if err != nil {
				return err
			}
			if err := records.Enqueue(ctx, tx, row); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the store the release wrote: %v", err)
	}
	pullRequests := `select issue || ' ' || coalesce(merge_forward::text, 'null') from pull_requests order by issue`
	before := rowsAsText(t, store, pullRequests)
	if len(before) != 6 || !strings.Contains(before[0], `"read"`) || !strings.Contains(before[1], `"read"`) || strings.Contains(before[2], `"read"`) {
		t.Fatalf("the pull requests the release wrote = %q, want a read alone, a read beside an ask and an ask alone for each project", before)
	}
	// LEGION-2's ask with its read taken off is LEGION-3's ask alone, under its own key.
	kept := append([]string{"LEGION-1 null", strings.Replace(before[2], "LEGION-3", "LEGION-2", 1)}, before[2:]...)

	block := wayBackOf(t, forwardMergeReadVersion, forwardMergeReadRelease)
	lines := strings.Split(strings.TrimSpace(block), "\n")
	if len(lines) < 3 || lines[0] != "begin;" || lines[len(lines)-1] != "commit;" {
		t.Fatalf("the way back of %s is not one transaction:\n%s", forwardMergeReadRelease, block)
	}
	conn := openWayBackConn(t, store)
	for run := 1; run <= 2; run++ {
		if _, err := conn.run(t, block, "LEGION"); err != nil {
			t.Fatalf("run %d of the way back for LEGION: %v", run, err)
		}
		if got, want := rowsAsText(t, store, `select issue || ' ' || kind from outbox order by id`),
			[]string{"OTHER-1 forward_merge_read", "LEGION-1 merge_queue_read"}; !slices.Equal(got, want) {
			t.Fatalf("the outbox after run %d of the way back = %q, want %q: LEGION's read goes, and every other row stays", run, got, want)
		}
		if got := rowsAsText(t, store, pullRequests); !slices.Equal(got, kept) {
			t.Fatalf("the pull requests after run %d of the way back = %q, from %q: want LEGION's read-only merge forward emptied, the read taken off "+
				"LEGION's ask beside it, LEGION's ask alone and OTHER's merge forwards as they were", run, got, before)
		}
		if got := rowsAsText(t, store, `select kind from outbox_kinds where kind = 'forward_merge_read'`); !slices.Equal(got, []string{"forward_merge_read"}) {
			t.Fatalf("outbox_kinds after run %d of the way back holds %q, want the kind kept for another project's daemon", run, got)
		}
		if got := rowsAsText(t, store, `select version::text from schema_version where version = $1`, forwardMergeReadVersion); len(got) != 0 {
			t.Fatalf("schema_version after run %d of the way back holds %q, want no row of %d", run, got, forwardMergeReadVersion)
		}
	}

	migrateThrough(t, store, forwardMergeReadVersion)
	if got := rowsAsText(t, store, `select version::text from schema_version where version = $1`, forwardMergeReadVersion); len(got) != 1 {
		t.Fatalf("schema_version after the roll forward holds %q, want the row of %d", got, forwardMergeReadVersion)
	}
	if err := queueRowOfKind(store, "forward_merge_read"); err != nil {
		t.Fatalf("queue a forward_merge_read row after the roll forward: %v", err)
	}
}
