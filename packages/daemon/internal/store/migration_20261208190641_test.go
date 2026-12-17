package store

import (
	"context"
	"encoding/json"
	"fmt"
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

func TestTheForwardMergeReadMigrationAddsItsIndependentColumnAndItsWayBackRemovesReadsDatabaseWide(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, forwardMergeReadVersion-1)
	const column = `select column_name::text from information_schema.columns where table_name = 'pull_requests' and column_name = 'forward_read'`
	if got := rowsAsText(t, store, column); len(got) != 0 {
		t.Fatalf("before the migration forward_read columns = %q, want none", got)
	}
	migrateThrough(t, store, forwardMergeReadVersion)
	if got := rowsAsText(t, store, column); !slices.Equal(got, []string{"forward_read"}) {
		t.Fatalf("after the migration forward_read columns = %q, want the new column", got)
	}

	// The read is written as the release that added the column encoded it (its record.ForwardRead):
	// the read's identity fields at the top level of the object. The types are gone from today's
	// record (20261219012127_move_reads), so the test spells the JSON itself.
	readOf := func(number int) string {
		return fmt.Sprintf(`{"id": "obs-1", "generation": 1, "task": "", "repo": "acme/widgets", "number": %d, "baseBranch": "main", "from": "a0", "head": "b0"}`, number)
	}
	ask := record.MergeForward{
		Head: "a0", Base: "main", Role: claim.RoleMerger, Phase: phase.Merging, Why: record.ConflictMergeNext,
		AskedAt: time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC), Landed: "b0",
	}
	type held struct{ asks, reads bool }
	rows := map[string]held{}
	for _, project := range []string{"LEGION", "OTHER"} {
		rows[project+"-1"] = held{reads: true}
		rows[project+"-2"] = held{asks: true, reads: true}
		rows[project+"-3"] = held{asks: true}
	}
	if err := Transact(context.Background(), store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		for at, key := range slices.Sorted(maps.Keys(rows)) {
			row := rows[key]
			// Each issue holds a distinct pull request under the repository-and-number key.
			number := 42 + at
			// The issue and its pull request are written in the columns their tables have at this
			// version: today's writers name columns later migrations add, such as
			// children_wait_owner (20261209072212_children_wait_owner) and draft
			// (20261212225005_pull_request_draft).
			if _, err := tx.Exec(ctx, `insert into issues (key, project, tree, repo, github_repo, default_branch, title, phase, generation,
				status, rank, last_dispatch_seq) values ($1, $2, $1, 'acme/widgets', 'acme/widgets', 'main', $1, 'merging', 1, 'retro', 'U', 1)`,
				key, strings.Split(key, "-")[0]); err != nil {
				return err
			}
			var mergeForward, forwardRead []byte
			var err error
			if row.asks {
				if mergeForward, err = json.Marshal(ask); err != nil {
					return err
				}
			}
			if row.reads {
				forwardRead = []byte(readOf(number))
			}
			if _, err = tx.Exec(ctx, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing,
				fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, merge_forward, forward_read)
				values ($1, 'acme/widgets', $2, $3, 'b0', now(), '[]', 0, 0, '[]', 0, '', '', 'open', $4, $5)`,
				key, number, "legion/"+key, mergeForward, forwardRead); err != nil {
				return err
			}
		}
		// The release queued a forward_merge_read row for each pending read. Its payload type is gone
		// from today's record, so each is queued as a merge-queue read and then given that kind: the
		// way back deletes by kind alone.
		for _, issue := range []string{"LEGION-1", "OTHER-1", "LEGION-1"} {
			row, err := record.NewOutboxRow(issue, record.MergeQueueRead{Number: 42, Head: "b0"}, time.Now().UTC())
			if err != nil {
				return err
			}
			if err := records.Enqueue(ctx, tx, row); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `update outbox set kind = 'forward_merge_read' where id in (select id from outbox order by id limit 2)`)
		return err
	}); err != nil {
		t.Fatalf("seed the store the release wrote: %v", err)
	}
	pullRequests := `select issue || ' ' || coalesce(merge_forward::text, 'null') from pull_requests order by issue`
	before := rowsAsText(t, store, pullRequests)
	if len(before) != 6 || before[0] != "LEGION-1 null" || before[3] != "OTHER-1 null" {
		t.Fatalf("the pull requests the release wrote = %q, want no ask on the read-only rows", before)
	}
	if got, want := rowsAsText(t, store, `select issue || ' ' || (forward_read is null)::text from pull_requests order by issue`),
		[]string{"LEGION-1 false", "LEGION-2 false", "LEGION-3 true", "OTHER-1 false", "OTHER-2 false", "OTHER-3 true"}; !slices.Equal(got, want) {
		t.Fatalf("the stored reads = %q, want %q: nil is SQL null and a read never creates an ask", got, want)
	}

	block := wayBackOf(t, forwardMergeReadVersion, forwardMergeReadRelease)
	lines := strings.Split(strings.TrimSpace(block), "\n")
	if len(lines) < 3 || lines[0] != "begin;" || lines[len(lines)-1] != "commit;" {
		t.Fatalf("the way back of %s is not one transaction:\n%s", forwardMergeReadRelease, block)
	}
	conn := openWayBackConn(t, store)
	for run := 1; run <= 2; run++ {
		if _, err := conn.run(t, block, ""); err != nil {
			t.Fatalf("run %d of the database-wide way back: %v", run, err)
		}
		if got, want := rowsAsText(t, store, `select issue || ' ' || kind from outbox order by id`),
			[]string{"LEGION-1 merge_queue_read"}; !slices.Equal(got, want) {
			t.Fatalf("the outbox after run %d of the way back = %q, want %q: both projects' reads go, and every other row stays", run, got, want)
		}
		if got := rowsAsText(t, store, pullRequests); !slices.Equal(got, before) {
			t.Fatalf("the pull requests after run %d of the way back = %q, from %q: want every ask unchanged", run, got, before)
		}
		if got := rowsAsText(t, store, column); len(got) != 0 {
			t.Fatalf("forward_read columns after run %d of the way back = %q, want none", run, got)
		}
		if got := rowsAsText(t, store, `select version::text from schema_version where version = $1`, forwardMergeReadVersion); len(got) != 0 {
			t.Fatalf("schema_version after run %d of the way back holds %q, want no row of %d", run, got, forwardMergeReadVersion)
		}
	}

	migrateThrough(t, store, forwardMergeReadVersion)
	if got := rowsAsText(t, store, column); !slices.Equal(got, []string{"forward_read"}) {
		t.Fatalf("after the roll forward forward_read columns = %q, want the column restored", got)
	}
	if got, want := rowsAsText(t, store, `select issue || ' ' || (forward_read is null)::text from pull_requests order by issue`),
		[]string{"LEGION-1 true", "LEGION-2 true", "LEGION-3 true", "OTHER-1 true", "OTHER-2 true", "OTHER-3 true"}; !slices.Equal(got, want) {
		t.Fatalf("the reads after the roll forward = %q, want %q: every existing row starts null", got, want)
	}
	if got := rowsAsText(t, store, pullRequests); !slices.Equal(got, before) {
		t.Fatalf("the asks after the roll forward = %q, want %q unchanged", got, before)
	}
	if got := rowsAsText(t, store, `select version::text from schema_version where version = $1`, forwardMergeReadVersion); len(got) != 1 {
		t.Fatalf("schema_version after the roll forward holds %q, want the row of %d", got, forwardMergeReadVersion)
	}
}
