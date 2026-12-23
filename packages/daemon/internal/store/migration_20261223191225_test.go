package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

// pullRequestSentReadVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it.
const pullRequestSentReadVersion = 20261223191225

// pullRequestSentReadRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const pullRequestSentReadRelease = "the release that keeps when each read of a pull request was sent"

// 20261223191225 adds pull_requests.sent_read, null on each row the release before wrote, and the
// release before's insert, which names each column it writes, still lands beside it, null too. A
// read sent written there reads back as written. The way back in the header (migrations.WayBack),
// run as an operator runs it through psql (one exec, the simple protocol), drops the column and
// deletes the migration's own row, keeping every pull request; a second run changes nothing. The
// roll-forward applies the migration again, and each row reads null.
func TestThePullRequestSentReadMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, pullRequestSentReadVersion-1)
	exec := func(statement string) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("run %q: %v", statement, err)
		}
	}
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('ACME-1', 'ACME-1', 'ACME', 'root', 'testing', 1, 'in_progress', 'A', 3)`)
	// The release before's insert of a pull request names each column it writes.
	const releaseBeforesInsert = `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, fix_attempts,
		blocked_attempts, check_runs, generation, snapshot, head_counted, state) values `
	exec(releaseBeforesInsert + `('ACME-1', 'acme/widgets', 1, 'legion/ACME-1', 'h1', now(), '[]', 0, 0, '[]', 1, '', '', 'open')`)
	applyVersion(t, store, pullRequestSentReadVersion)
	exec(releaseBeforesInsert + `('ACME-1', 'acme/widgets', 2, 'legion/ACME-1.b', 'h2', now(), '[]', 0, 0, '[]', 1, '', '', 'open')`)
	const sent = `select number || ' ' || coalesce(sent_read::text, 'null') from pull_requests order by number`
	if got, want := rowsAsText(t, store, sent), []string{"1 null", "2 null"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the reads sent after the migration = %v, want %v: no read before it kept when it was sent", got, want)
	}
	exec(`update pull_requests set sent_read = '{"head": "h1", "at": "2026-12-23T19:12:25.000999Z"}' where number = 1`)
	if got, want := rowsAsText(t, store, sent), []string{`1 {"at": "2026-12-23T19:12:25.000999Z", "head": "h1"}`, "2 null"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the reads sent after a write = %v, want %v", got, want)
	}

	const left = `select row((select count(*) from pull_requests), (select count(*) from schema_version where version = 20261223191225),
		(select count(*) from information_schema.columns where table_name = 'pull_requests' and column_name = 'sent_read'))::text`
	for run := 1; run <= 2; run++ {
		exec(wayBackOf(t, pullRequestSentReadVersion, pullRequestSentReadRelease))
		if got, want := rowsAsText(t, store, left), []string{"(2,0,0)"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("after run %d of the way back (pull requests, the migration's row, the column) = %v, want %v", run, got, want)
		}
	}
	// The release before writes on after the way back.
	exec(releaseBeforesInsert + `('ACME-1', 'acme/widgets', 3, 'legion/ACME-1.c', 'h3', now(), '[]', 0, 0, '[]', 1, '', '', 'open')`)

	applyVersion(t, store, pullRequestSentReadVersion)
	if got, want := rowsAsText(t, store, sent), []string{"1 null", "2 null", "3 null"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the reads sent after the roll-forward = %v, want %v", got, want)
	}
}
