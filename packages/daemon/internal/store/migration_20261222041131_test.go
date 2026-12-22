package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

// daemonClosesNoPullRequestVersion is the version of the migration this file tests.
const daemonClosesNoPullRequestVersion = 20261222041131

// 20261222041131 turns each queued close of task pull requests into a pr-obsolete notice to the
// issue's architect for each pull request it names that the record does not hold closed or merged,
// and deletes the close. On an old database, LEGION-1's merge queued the close of #41 and #43 with
// `Merged in #42.`, #43 closed before the daemon ran it, and LEGION-2's plan removal queued the close
// of #44, whose row the removal deleted. The migration leaves a notice for #41 and #44 and none for
// #43. Its way back deletes those notices, which the release before refuses, and restores
// close_comments empty; a roll-forward then applies again with no queued close.
func TestTheQueuedPullRequestClosesBecomeNoticesToTheOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, daemonClosesNoPullRequestVersion-1)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, key := range []string{"LEGION-1", "LEGION-2"} {
		exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, repo, github_repo)
			values ($1, $1, 'LEGION', 'closes task pull requests', 'verifying', 1, 'in_progress', 'A', 1, 'acme/widgets', 'acme/widgets')`, key)
	}
	for _, pr := range []struct {
		number int
		state  string
	}{{41, "open"}, {42, "merged"}, {43, "closed"}} {
		exec(`insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, fix_attempts,
			blocked_attempts, check_runs, generation, snapshot, head_counted, state)
			values ('LEGION-1', 'acme/widgets', $1::integer, 'legion/LEGION-1.' || $1::integer, 'head-' || $1::integer, now(), '[]', 0, 0, '[]', 1, '', '', $2)`,
			pr.number, pr.state)
	}
	exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('task_pull_requests_close', 'LEGION-1', '{"generation": 1, "numbers": [41, 43], "comment": "Merged in #42."}', 0, now(), ''),
		('task_pull_requests_close', 'LEGION-2', '{"generation": 1, "numbers": [44], "comment": "Task c was removed from the plan."}', 2, now(), 'GitHub answered 502')`)

	migrateThrough(t, st, daemonClosesNoPullRequestVersion)
	if got := rowsAsText(t, st, `select count(*)::text from outbox where kind = 'task_pull_requests_close'`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("queued closes after the migration = %v, want none", got)
	}
	notices := rowsAsText(t, st, `select issue || ' ' || (payload->>'role') || ': ' || (payload->>'reason') from outbox
		where kind = 'notice' and payload->>'kind' = 'pr-obsolete' order by issue, payload->>'reason'`)
	want := []string{
		`LEGION-1 architect: Pull request acme/widgets#41 of a task of LEGION-1 was queued to be closed with the comment "Merged in #42.", ` +
			`but Legion closes no pull request now. Read it on GitHub, and close it with that comment if it is still open and its work is no longer needed.`,
		`LEGION-2 architect: Pull request acme/widgets#44 of a task of LEGION-2 was queued to be closed with the comment "Task c was removed from the plan.", ` +
			`but Legion closes no pull request now. Read it on GitHub, and close it with that comment if it is still open and its work is no longer needed.`,
	}
	if !reflect.DeepEqual(notices, want) {
		t.Fatalf("pr-obsolete notices after the migration =\n%s\nwant\n%s", strings.Join(notices, "\n"), strings.Join(want, "\n"))
	}
	if got := rowsAsText(t, st, `select coalesce(to_regclass('close_comments')::text, 'none') || ' ' ||
		coalesce(to_regclass('close_default_refs')::text, 'none')`); !reflect.DeepEqual(got, []string{"none close_default_refs"}) {
		t.Fatalf("after the migration close_comments and close_default_refs = %v, want none and the table", got)
	}

	exec(wayBackOf(t, daemonClosesNoPullRequestVersion, "the release that closes task pull requests"))
	if got := rowsAsText(t, st, `select count(*)::text from outbox where kind = 'notice' and payload->>'kind' = 'pr-obsolete'`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("pr-obsolete notices after the way back = %v, want none: the release before refuses the kind", got)
	}
	if got := rowsAsText(t, st, `select coalesce(to_regclass('close_comments')::text, 'none') || ' ' ||
		coalesce(to_regclass('close_default_refs')::text, 'none')`); !reflect.DeepEqual(got, []string{"close_comments none"}) {
		t.Fatalf("after the way back close_comments and close_default_refs = %v, want the table and none", got)
	}
	migrateThrough(t, st, daemonClosesNoPullRequestVersion)
}
