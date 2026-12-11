package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// mergeRerunVersion is the migration that adds the run again beside a merge and the merger's hold.
const mergeRerunVersion = 20261211185532

// pullRequestOfReleaseBefore is plain SQL: the open pull request #number of key, written with a
// column list that names no merge_rerun, as the release before this migration writes one
// (record's PutPullRequest names each column it writes).
func pullRequestOfReleaseBefore(key string, number int) string {
	return fmt.Sprintf(`insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, cancelled, fix_attempts, blocked_attempts,
		check_runs, generation, snapshot, head_counted, planned_red, review_seen, state, checked_head, required_workflows,
		required_workflows_head, mergeability, merge_state, base) values
		('%[1]s', 'sjawhar/legion', %[2]d, 'legion/%[1]s', 'head-%[1]s', now(), '[]', '[]', 0, 0, '[]',
		1, '', '', false, 0, 'open', '', '[]', '', 'MERGEABLE', 'clean', 'main')`, key, number)
}

// Why a run runs its step again beside its task's merge (step_starts.rerun) and the hold of the
// merger while it runs (pull_requests.merge_rerun) are nullable jsonb columns with no default other
// than null. Before the migration both are unknown, the negative controls. After it, a run and a
// pull request the release before wrote, before the migration or in flight after it with its own
// column lists, read null in each, and each column takes a value. The way back drops both columns
// and its version row and runs twice; the release before's inserts still succeed after it. The
// roll forward adds both columns again, null on every row, and the way back runs twice more after
// ways back that dropped step_starts and pull_requests.
// One-site control in migrations/20261211185532_merge_rerun.up.sql:
// old: -- alter table if exists pull_requests drop column if exists merge_rerun;
// new: -- alter table if exists pull_requests drop column if exists merge_rerun_kept;
// The way-back assertion fails with "the way back must drop pull_requests.merge_rerun".
func TestMergeRerunMigrationAddsTheRunCauseAndTheMergerHoldAndItsWayBackDropsThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, mergeRerunVersion-1)
	exec := func(statement string) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-208', 'LEGION-208', 'LEGION', 'LEGION-208', 'merging', 1, 'in_progress', 'A', 1),
		('LEGION-209', 'LEGION-209', 'LEGION', 'LEGION-209', 'merging', 1, 'in_progress', 'B', 1),
		('LEGION-210', 'LEGION-210', 'LEGION', 'LEGION-210', 'merging', 1, 'in_progress', 'C', 1)`)
	exec(runOfReleaseBefore("LEGION-208", "ended"))
	exec(pullRequestOfReleaseBefore("LEGION-208", 61))
	for _, read := range []struct{ query, column string }{{`select rerun from step_starts`, "rerun"}, {`select merge_rerun from pull_requests`, "merge_rerun"}} {
		if _, err := st.Pool().Exec(ctx, read.query); err == nil || !strings.Contains(err.Error(), read.column) {
			t.Fatalf("reading %s before the migration = %v, want the unknown-column negative control", read.column, err)
		}
	}

	migrateThrough(t, st, mergeRerunVersion)
	for _, column := range []struct{ table, name string }{{"step_starts", "rerun"}, {"pull_requests", "merge_rerun"}} {
		if got, want := columnShape(t, st, column.table, column.name), "jsonb nullable=YES default="; got != want {
			t.Fatalf("%s.%s after the migration is %q, want %q", column.table, column.name, got, want)
		}
	}
	exec(runOfReleaseBefore("LEGION-209", "open"))
	exec(pullRequestOfReleaseBefore("LEGION-209", 62))
	const runs = `select issue || ':' || (rerun is null)::text from step_starts order by issue`
	const holds = `select issue || ':' || (merge_rerun is null)::text from pull_requests order by issue`
	if got := rowsAsText(t, st, runs); !slices.Equal(got, []string{"LEGION-208:true", "LEGION-209:true"}) {
		t.Fatalf("a run the release before wrote, before the migration or in flight after it, must read no rerun: %v", got)
	}
	if got := rowsAsText(t, st, holds); !slices.Equal(got, []string{"LEGION-208:true", "LEGION-209:true"}) {
		t.Fatalf("a pull request the release before wrote, before the migration or in flight after it, must hold no merger: %v", got)
	}
	exec(`update step_starts set rerun = '{"cause":"own_head","head":"fixed-a"}' where issue = 'LEGION-209'`)
	exec(`update pull_requests set merge_rerun = '{"head":"fixed-a","cause":"own_head","stage":"held"}' where issue = 'LEGION-209'`)
	if got := rowsAsText(t, st, `select (rerun->>'head') || ':' || (select merge_rerun->>'stage' from pull_requests where issue = 'LEGION-209')
		from step_starts where issue = 'LEGION-209'`); !slices.Equal(got, []string{"fixed-a:held"}) {
		t.Fatalf("the run's rerun and the merger's hold must each take a value after the migration: %v", got)
	}

	back := wayBackOf(t, mergeRerunVersion, "the run again beside a merge and the merger's hold")
	exec(back)
	exec(back)
	if got := columnShape(t, st, "step_starts", "rerun"); got != "" {
		t.Fatalf("the way back must drop step_starts.rerun: %q", got)
	}
	if got := columnShape(t, st, "pull_requests", "merge_rerun"); got != "" {
		t.Fatalf("the way back must drop pull_requests.merge_rerun: %q", got)
	}
	if got := timesRecorded(t, st, mergeRerunVersion); got != 0 {
		t.Fatalf("the way back must delete its version row: %d", got)
	}
	exec(runOfReleaseBefore("LEGION-210", "open"))
	exec(pullRequestOfReleaseBefore("LEGION-210", 63))

	migrateThrough(t, st, mergeRerunVersion)
	if got := rowsAsText(t, st, runs); !slices.Equal(got, []string{"LEGION-208:true", "LEGION-209:true", "LEGION-210:true"}) {
		t.Fatalf("the roll forward must add the rerun again, null on every run: %v", got)
	}
	if got := rowsAsText(t, st, holds); !slices.Equal(got, []string{"LEGION-208:true", "LEGION-209:true", "LEGION-210:true"}) {
		t.Fatalf("the roll forward must add the merger's hold again, null on every pull request: %v", got)
	}
	// Selected shapes, not a full release rollback sequence: ways back that dropped the tables.
	exec(`drop table step_starts cascade`)
	exec(back)
	exec(back)
	exec(`drop table pull_requests cascade`)
	exec(back)
	exec(back)
	if got := timesRecorded(t, st, mergeRerunVersion); got != 0 {
		t.Fatalf("the way back after the tables were dropped must delete its version row: %d", got)
	}
}
