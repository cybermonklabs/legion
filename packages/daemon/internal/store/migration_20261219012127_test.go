package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const moveReadsVersion = 20261219012127

const moveReadsRelease = "the release that judges each move of a pull request's head"

// 20261219012127 turns each forward read into one move read and drops forward_read with the queued
// forward_merge_read rows. A read answered as a forward merge is judged forward, any other read
// answer is judged not forward, a read with no answer or one Dispatch could not read stays owed, and
// a read that moves nothing is dropped. Its way back adds forward_read back, null, and drops
// move_reads; a roll forward adds move_reads again.
func TestTheMoveReadsMigrationJudgesEachForwardReadAndItsWayBackRestoresAnEmptyColumn(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, moveReadsVersion-1)
	reads := map[string]string{
		"LEGION-1": `{"id": "r1", "from": "a0", "head": "b0", "answer": {"read": true, "forward_merge_only": true}}`,
		"LEGION-2": `{"id": "r2", "from": "a0", "head": "b0", "answer": {"read": true, "base_merges_only": true}}`,
		"LEGION-3": `{"id": "r3", "from": "a0", "head": "b0", "answer": {"read": true, "forward_merge_only": false}}`,
		"LEGION-4": `{"id": "r4", "from": "a0", "head": "b0"}`,
		"LEGION-5": `{"id": "r5", "from": "a0", "head": "b0", "answer": {"read": false, "reason": "the worker timed out"}}`,
		"LEGION-6": `{"id": "r6", "from": "b0", "head": "b0"}`,
		"LEGION-7": ``,
	}
	if err := Transact(context.Background(), store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for at, key := range slices.Sorted(func(yield func(string) bool) {
			for key := range reads {
				if !yield(key) {
					return
				}
			}
		}) {
			if _, err := tx.Exec(ctx, `insert into issues (key, project, tree, repo, github_repo, default_branch, title, phase, generation,
				status, rank, last_dispatch_seq) values ($1, 'LEGION', $1, 'acme/widgets', 'acme/widgets', 'main', $1, 'merging', 1, 'retro', 'U', 1)`,
				key); err != nil {
				return err
			}
			var forwardRead any
			if reads[key] != "" {
				forwardRead = reads[key]
			}
			if _, err := tx.Exec(ctx, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing,
				fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, forward_read)
				values ($1, 'acme/widgets', $2, $3, 'b0', now(), '[]', 0, 0, '[]', 0, '', '', 'open', $4::jsonb)`,
				key, 42+at, "legion/"+key, forwardRead); err != nil {
				return err
			}
		}
		records := record.NewStore()
		for _, issue := range []string{"LEGION-4", "LEGION-1"} {
			row, err := record.NewOutboxRow(issue, record.MergeQueueRead{Number: 42, Head: "b0"}, time.Now().UTC())
			if err != nil {
				return err
			}
			if err := records.Enqueue(ctx, tx, row); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `update outbox set kind = 'forward_merge_read' where issue = 'LEGION-4'`)
		return err
	}); err != nil {
		t.Fatalf("seed the store the release wrote: %v", err)
	}

	migrateThrough(t, store, moveReadsVersion)
	const moves = `select issue || ' ' || coalesce(move_reads::text, 'null') from pull_requests order by issue`
	want := []string{
		`LEGION-1 [{"sha": "b0", "before": "a0", "forward": true}]`,
		`LEGION-2 [{"sha": "b0", "before": "a0", "forward": true}]`,
		`LEGION-3 [{"sha": "b0", "before": "a0", "forward": false}]`,
		`LEGION-4 [{"sha": "b0", "before": "a0"}]`,
		`LEGION-5 [{"sha": "b0", "before": "a0"}]`,
		`LEGION-6 null`,
		`LEGION-7 null`,
	}
	if got := rowsAsText(t, store, moves); !slices.Equal(got, want) {
		t.Fatalf("the move reads after the migration = %q, want %q", got, want)
	}
	const forwardColumn = `select column_name::text from information_schema.columns where table_name = 'pull_requests' and column_name = 'forward_read'`
	if got := rowsAsText(t, store, forwardColumn); len(got) != 0 {
		t.Fatalf("forward_read columns after the migration = %q, want none", got)
	}
	if got, want := rowsAsText(t, store, `select issue || ' ' || kind from outbox order by id`), []string{"LEGION-1 merge_queue_read"}; !slices.Equal(got, want) {
		t.Fatalf("the outbox after the migration = %q, want %q: every forward_merge_read row goes, every other stays", got, want)
	}

	block := wayBackOf(t, moveReadsVersion, moveReadsRelease)
	lines := strings.Split(strings.TrimSpace(block), "\n")
	if len(lines) < 3 || lines[0] != "begin;" || lines[len(lines)-1] != "commit;" {
		t.Fatalf("the way back of %s is not one transaction:\n%s", moveReadsRelease, block)
	}
	conn := openWayBackConn(t, store)
	const movesColumn = `select column_name::text from information_schema.columns where table_name = 'pull_requests' and column_name = 'move_reads'`
	for run := 1; run <= 2; run++ {
		if _, err := conn.run(t, block, ""); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
		if got := rowsAsText(t, store, movesColumn); len(got) != 0 {
			t.Fatalf("move_reads columns after run %d of the way back = %q, want none", run, got)
		}
		if got, want := rowsAsText(t, store, `select issue || ' ' || (forward_read is null)::text from pull_requests where issue = 'LEGION-1'`),
			[]string{"LEGION-1 true"}; !slices.Equal(got, want) {
			t.Fatalf("forward_read after run %d of the way back = %q, want %q: back, and null", run, got, want)
		}
		if got := rowsAsText(t, store, `select version::text from schema_version where version = $1`, moveReadsVersion); len(got) != 0 {
			t.Fatalf("schema_version after run %d of the way back holds %q, want no row of %d", run, got, moveReadsVersion)
		}
	}
	migrateThrough(t, store, moveReadsVersion)
	if got := rowsAsText(t, store, moves); !slices.Equal(got, []string{"LEGION-1 null", "LEGION-2 null", "LEGION-3 null",
		"LEGION-4 null", "LEGION-5 null", "LEGION-6 null", "LEGION-7 null"}) {
		t.Fatalf("the move reads after the roll forward = %q, want every row null", got)
	}
}
