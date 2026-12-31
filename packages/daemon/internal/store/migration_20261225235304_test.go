package store

import (
	"context"
	"reflect"
	"slices"
	"testing"
)

const claimsOverVersion = 20261225235304
const openCheckClaimsOverVersion = 20261228174929

func TestTheUpgradeQueuesEveryRetiredClaimAndLaunchesEveryUncertainOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, claimsOverVersion-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'a closed root', 'done', 1, 'done', 'A', 1),
		('LEGION-2', 'LEGION-2', 'LEGION', 'a root at work', 'implementing', 1, 'in_progress', 'B', 1)`)
	execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, state, session, session_file, locator,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select token, 'legion', issue, issue, role, 1, state, 'ses_' || token, 'ses_' || token || '.jsonl',
			case when state = 'retired' then null else jsonb_build_object('runtime', 'tmux', 'claim', token, 'incarnation', '31001:900001',
				'tmux', jsonb_build_object('window', '@3', 'pane', '%41')) end, 0, 0, 0, 0
		from (values ('legion-legion-legion-1-architect', 'LEGION-1', 'architect', 'retired'),
			('legion-legion-legion-2-architect', 'LEGION-2', 'architect', 'retired'),
			('legion-legion-legion-2-implementer', 'LEGION-2', 'implementer', 'launch_uncertain'),
			('legion-legion-legion-2-tester', 'LEGION-2', 'tester', 'ready')) seed(token, issue, role, state)`)

	migrateThrough(t, st, claimsOverVersion)

	const claims = `select token || ' ' || state || ' ' || (case when locator is null then 'no-process' else 'process' end) ||
		' ' || session || ' ' || (case when over then 'over' else 'live' end) from claims order by token`
	if got, want := rowsAsText(t, st, claims), []string{
		"legion-legion-legion-1-architect queued no-process ses_legion-legion-legion-1-architect over",
		"legion-legion-legion-2-architect queued no-process ses_legion-legion-legion-2-architect live",
		"legion-legion-legion-2-implementer launching process ses_legion-legion-legion-2-implementer live",
		"legion-legion-legion-2-tester ready process ses_legion-legion-legion-2-tester live",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade the claims are %q, want %q", got, want)
	}
	for _, state := range []string{"retired", "launch_uncertain"} {
		if _, err := st.Pool().Exec(ctx, `update claims set state = $1 where token = 'legion-legion-legion-2-tester'`, state); err == nil {
			t.Errorf("the upgraded schema accepted the claim state %s", state)
		}
	}
	if left := rowsAsText(t, st, `select column_name::text from information_schema.columns
		where table_name = 'claims' and column_name = 'retired'`); len(left) != 0 {
		t.Fatalf("after the upgrade the claims table still has the column %q", left)
	}
	if got, want := rowsAsText(t, st, `select pg_get_indexdef('claims_live'::regclass)`),
		[]string{"CREATE INDEX claims_live ON public.claims USING btree (project, tree) WITH (deduplicate_items=off) WHERE (NOT over)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade claims_live is %q, want %q", got, want)
	}
	applyVersion(t, st, endKeptTaskVersion)
	applyVersion(t, st, claimsReleaseStoppedVersion)
	applyVersion(t, st, IssueStoppedByVersion)
	tokens := rowsAsText(t, st, `select token from claims where project = 'legion' and not over order by token`)
	if want := []string{"legion-legion-legion-2-architect", "legion-legion-legion-2-implementer", "legion-legion-legion-2-tester"}; !reflect.DeepEqual(tokens, want) {
		t.Fatalf("after the upgrade the live claims are %q, want %q: the closed root's queued architect is over", tokens, want)
	}

	execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, state, session, session_file,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
		('legion-legion-legion-2-reviewer', 'legion', 'LEGION-2', 'LEGION-2', 'reviewer', 1, 'queued', 'ses_reviewer', '', 0, 0, 0, 0)`)
	if err := runWayBack(t, st, wayBackOf(t, claimsReleaseStoppedVersion, "the project release's stop mark")); err != nil {
		t.Fatalf("run the way back of %d: %v", claimsReleaseStoppedVersion, err)
	}
	if err := runWayBack(t, st, wayBackOf(t, endKeptTaskVersion, "the end's kept task")); err != nil {
		t.Fatalf("run the way back of %d: %v", endKeptTaskVersion, err)
	}
	if err := runWayBack(t, st, wayBackOf(t, claimsOverVersion, "the over mark")); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	if got, want := rowsAsText(t, st, `select token || ' ' || state from claims order by token`), []string{
		"legion-legion-legion-1-architect retired",
		"legion-legion-legion-2-architect retired",
		"legion-legion-legion-2-implementer launching",
		"legion-legion-legion-2-reviewer queued",
		"legion-legion-legion-2-tester ready",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the way back the claims are %q, want %q", got, want)
	}
}

// The checker of a done issue keeps its claim: the over mark says the workflow left the claim
// behind, and a production check that is still open is work the issue's close waits for (R22). A
// queued claim marked over is read as no live claim of that role, so a boot replays nothing for
// the checker and the open check is never looked at again, whatever the live read then decides.
func TestAQueuedCheckerOfADoneIssueIsNotOverWhileItsCheckIsOpen(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, claimsOverVersion-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'a checked root', 'verifying', 1, 'in_progress', 'A', 1),
		('LEGION-2', 'LEGION-2', 'LEGION', 'a checked root whose check closed', 'verifying', 1, 'in_progress', 'B', 1)`)
	execAll(t, st, `insert into production_checks (issue, project, tree, repo, pr_number, merge_sha, opened_at, bound_at, role, closed_at, outcome) values
		('LEGION-1', 'LEGION', 'LEGION-1', 'acme/legion', 41, 'c0ffee', now(), now(), 'tester', null, null),
		('LEGION-2', 'LEGION', 'LEGION-2', 'acme/legion', 42, 'decaf0', now(), now(), 'tester', now(), 'recorded')`)
	execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, state, session, session_file,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select token, 'legion', issue, issue, role, 1, 'retired', 'ses_' || token, 'ses_' || token || '.jsonl', 0, 0, 0, 0
		from (values ('legion-legion-legion-1-tester', 'LEGION-1', 'tester'),
			('legion-legion-legion-1-architect', 'LEGION-1', 'architect'),
			('legion-legion-legion-2-tester', 'LEGION-2', 'tester')) seed(token, issue, role)`)
	execAll(t, st, `update issues set status = 'done' where key in ('LEGION-1', 'LEGION-2')`)

	migrateThrough(t, st, unownedReleaseRemovedVersion)

	const marks = `select token || ' ' || (case when over then 'over' else 'live' end) from claims order by token`
	if got, want := rowsAsText(t, st, marks), []string{
		"legion-legion-legion-1-architect over",
		"legion-legion-legion-1-tester over",
		"legion-legion-legion-2-tester over",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("before upgrading the marks are %q, want %q: the recorded migration marks even the open check's checker over", got, want)
	}

	migrateThrough(t, st, openCheckClaimsOverVersion)

	live := []string{
		"legion-legion-legion-1-architect over",
		"legion-legion-legion-1-tester live",
		"legion-legion-legion-2-tester over",
	}
	if got := rowsAsText(t, st, marks); !reflect.DeepEqual(got, live) {
		t.Fatalf("the upgrade's backfill marks %q, want %q: only the checker of the open check stays live", got, live)
	}
	execAll(t, st, `update issues set status = 'in_progress' where key = 'LEGION-1'`)
	if got, want := rowsAsText(t, st, marks), []string{
		"legion-legion-legion-1-architect live",
		"legion-legion-legion-1-tester live",
		"legion-legion-legion-2-tester over",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the issue's return the marks are %q, want %q", got, want)
	}
	execAll(t, st, `update issues set status = 'done' where key = 'LEGION-1'`)
	if got := rowsAsText(t, st, marks); !reflect.DeepEqual(got, live) {
		t.Fatalf("after the issue's return and close the marks are %q, want %q: the status trigger spares the open check's checker", got, live)
	}
	execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, state, session, session_file,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
		('legion-legion-legion-1-tester-2', 'legion', 'LEGION-1', 'LEGION-1', 'tester', 1, 'queued', 'ses_two', '', 0, 0, 0, 0),
		('legion-legion-legion-1-reviewer', 'legion', 'LEGION-1', 'LEGION-1', 'reviewer', 1, 'queued', 'ses_reviewer', '', 0, 0, 0, 0)`)
	written := append([]string{"legion-legion-legion-1-reviewer over", "legion-legion-legion-1-tester-2 live"}, live...)
	slices.Sort(written)
	if got := rowsAsText(t, st, marks); !reflect.DeepEqual(got, written) {
		t.Fatalf("after the writes the marks are %q, want %q: the row trigger spares the open check's checker", got, written)
	}
	execAll(t, st, `update production_checks set closed_at = now(), outcome = 'recorded' where issue = 'LEGION-1'`)
	execAll(t, st, `update claims set state = 'queued' where token = 'legion-legion-legion-1-tester'`)
	closed := []string{
		"legion-legion-legion-1-architect over",
		"legion-legion-legion-1-reviewer over",
		"legion-legion-legion-1-tester over",
		"legion-legion-legion-1-tester-2 live",
		"legion-legion-legion-2-tester over",
	}
	if got := rowsAsText(t, st, marks); !reflect.DeepEqual(got, closed) {
		t.Fatalf("after the check closed and the claim was written the marks are %q, want %q: nothing waits for a closed check", got, closed)
	}

	execAll(t, st,
		`delete from claims where token = 'legion-legion-legion-1-tester-2'`,
		`update production_checks set closed_at = null, outcome = null where issue = 'LEGION-1'`,
		`update claims set state = 'queued' where token = 'legion-legion-legion-1-tester'`)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("upgrade to the current claim reader's schema: %v", err)
	}
	current, err := st.LiveClaims(t.Context(), "legion")
	if err != nil {
		t.Fatal(err)
	}
	if len(current) != 1 || string(current[0].Token) != "legion-legion-legion-1-tester" {
		t.Fatalf("the current claim reader returned %+v, want the one queued checker of the open check", current)
	}
}
