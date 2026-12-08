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

const forwardMergeReadVersion = 20261208190641

const forwardMergeReadRelease = "the release that records a forward-merge read"

// 20261208190641 inserts the outbox kind forward_merge_read into outbox_kinds, so the outbox takes
// a row of it, which the foreign key refused before the migration (23503). Its way back deletes
// one project's queued forward_merge_read rows, removes read from its pull_requests.merge_forward
// entries (emptying a read-only container), leaves other projects' rows and outbox_kinds intact,
// deletes schema_version 20261208190641, is idempotent, and rolls forward cleanly.
func TestTheForwardMergeReadMigrationAddsItsKindAndItsWayBackTakesOutOneProjectsReads(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, forwardMergeReadVersion-1)
	if err := queueRowOfKind(store, "forward_merge_read"); !refusedForItsKind(err) {
		t.Fatalf("queueing a forward_merge_read row before the migration = %v, want the foreign key to refuse it (23503)", err)
	}
	migrateThrough(t, store, forwardMergeReadVersion)

	pending := record.ForwardMergeRead{ID: "obs-1", Generation: 1, Repo: "acme/widgets", Number: 42, BaseBranch: "main", From: "a0", Head: "b0"}
	read := &record.ForwardRead{ForwardMergeRead: pending}
	ask := record.MergeForward{
		Head: "a0", Base: "main", Role: claim.RoleMerger, Phase: phase.Merging, Why: record.ConflictMergeNext,
		AskedAt: time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC), Landed: "b0",
	}
	beside := ask
	beside.Read = read
	held := map[string]*record.MergeForward{}
	for _, project := range []string{"LEGION", "OTHER"} {
		held[project+"-1"], held[project+"-2"], held[project+"-3"] = &record.MergeForward{Read: read}, &beside, &ask
	}
	if err := Transact(context.Background(), store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		for _, key := range slices.Sorted(maps.Keys(held)) {
			if err := records.PutIssue(ctx, tx, record.Issue{
				Key: key, Project: strings.Split(key, "-")[0], Tree: key, Repo: "acme/widgets",
				GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: key, Phase: phase.Merging, Generation: 1, Status: "retro", Rank: "U",
				LastDispatchSeq: 1,
			}); err != nil {
				return err
			}
			if err := records.PutPullRequest(ctx, tx, record.PullRequest{
				State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets", Number: 42,
				Branch: "legion/" + key, HeadSHA: "b0", Failing: []string{}, MergeForward: held[key],
			}); err != nil {
				return err
			}
		}
		for _, payload := range []struct {
			issue   string
			payload record.OutboxPayload
		}{
			{"LEGION-1", pending},
			{"OTHER-1", pending},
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
