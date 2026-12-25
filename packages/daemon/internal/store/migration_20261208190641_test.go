package store

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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

	pending := record.ForwardMergeRead{ID: "obs-1", Generation: 1, Repo: "acme/widgets", Number: 42, BaseBranch: "main", From: "a0", Head: "b0"}
	read := &record.ForwardRead{ForwardMergeRead: pending}
	ask := `{"head":"a0","base":"main","role":"merger","phase":"merging","why":"merge-next","askedAt":"2026-12-08T00:00:00Z","landed":"b0"}`
	type pullFixture struct {
		number int
		read   *record.ForwardRead
		ask    *string
	}
	held := map[string]pullFixture{}
	for _, project := range []string{"LEGION", "OTHER"} {
		held[project+"-1"] = pullFixture{read: read}
		held[project+"-2"] = pullFixture{ask: &ask, read: read}
		held[project+"-3"] = pullFixture{ask: &ask}
	}
	if err := Transact(context.Background(), store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for at, key := range slices.Sorted(maps.Keys(held)) {
			pr := held[key]
			pr.number = 42 + at
			if pr.read != nil {
				read := *pr.read
				read.Number = pr.number
				pr.read = &read
			}
			held[key] = pr
			if _, err := tx.Exec(ctx, `insert into issues (key, project, tree, repo, github_repo, default_branch, title, phase, generation,
				status, rank, last_dispatch_seq) values ($1, $2, $1, 'acme/widgets', 'acme/widgets', 'main', $1, 'merging', 1, 'retro', 'U', 1)`,
				key, strings.Split(key, "-")[0]); err != nil {
				return err
			}
			var forwardRead []byte
			var err error
			if pr.read != nil {
				if forwardRead, err = json.Marshal(pr.read); err != nil {
					return err
				}
			}
			if _, err = tx.Exec(ctx, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing,
				fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, merge_forward, forward_read)
				values ($1, 'acme/widgets', $2, $3, 'b0', now(), '[]', 0, 0, '[]', 0, '', '', 'open', $4, $5)`,
				key, pr.number, "legion/"+key, pr.ask, forwardRead); err != nil {
				return err
			}
		}
		for _, payload := range []struct {
			issue   string
			payload record.OutboxPayload
		}{
			{"LEGION-1", held["LEGION-1"].read.ForwardMergeRead},
			{"OTHER-1", held["OTHER-1"].read.ForwardMergeRead},
			{"LEGION-1", record.MergeQueueRead{Number: 42, Head: "b0"}},
		} {
			row, err := record.NewOutboxRow(payload.issue, payload.payload, time.Now().UTC())
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ($1, $2, $3, 0, $4, '')`, string(row.Kind), row.Issue, row.Payload, row.NextAt); err != nil {
				return err
			}
		}
		return nil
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
