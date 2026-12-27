package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	unstoppedClaimToken = "legion-legion-legion-621-tester"
	unrunStopClaimToken = "legion-legion-legion-622-tester"
)

var spentStopSeed = append(slices.Clone(claimsStopSeed),
	`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-621', 'LEGION-621', 'legion', 'a claim retired with no stop', 'implementing', 1, 'in_progress', 'B', 1),
		('LEGION-622', 'LEGION-622', 'legion', 'a claims stop whose later start waits', 'implementing', 1, 'in_progress', 'C', 1)`,
	`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state, launch_failures,
		prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry, stopped_at, last_start_row, retired_at_write_mark)
		values ('`+unstoppedClaimToken+`', 'legion', 'LEGION-621', 'LEGION-621', 'tester', 1, 7, 'ses-u', '', 'retired',
			0, 0, 0, 0, 1, 3, null, 900, 0),
		('`+unrunStopClaimToken+`', 'legion', 'LEGION-622', 'LEGION-622', 'tester', 1, 7, 'ses-w', '', 'retired',
			0, 0, 0, 0, 1, 3, '2026-12-20T12:00:00Z', 900, 100)`,
	`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, write_mark) values
		(2112, 'supervise', 'LEGION-621', '{"op":"start","tree":"LEGION-621","role":"tester","generation":1}', 0, now(), '', 110),
		(2122, 'supervise', 'LEGION-622', '{"op":"start","tree":"LEGION-622","role":"tester","generation":1}', 0, now(), '', 110)`,
	`select setval(pg_get_serial_sequence('outbox', 'id'), (select max(id) from outbox))`,
)

func stopOf(token string) string {
	return `select state || ' ' || retired_at_write_mark::text || ' ' ||
		coalesce(to_char(stopped_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI'), '-') || ' ' || coalesce(locator->>'incarnation', '-')
		from claims where token = '` + token + `'`
}

// A claims stop the conversion captured is spent once a later start of the claim ran. When the
// claim's issue then leaves the workflow, which marks the claim over and so retired again by the
// way back of 20261225235304, the downgrade puts back neither the stop's mark nor its stopped_at:
// the claim reads as a claim the 6ca8f1c4 store retired with no stop reads after the same run and
// the same end. Its control is a claims stop whose later start is still queued at that end, which
// reads as the 6ca8f1c4 store stopped it.
func TestTheDowngradePutsNoClaimsStopBackOnceALaterStartRan(t *testing.T) {
	t.Parallel()
	const project = "INVSTOPSPENT"
	old, dsn := sOldStore(t)
	execAll(t, old, spentStopSeed...)
	stopped, unstopped, unrun := oneRow(t, old, stopOf(claimsStopToken)), oneRow(t, old, stopOf(unstoppedClaimToken)),
		oneRow(t, old, stopOf(unrunStopClaimToken))
	if stopped == unstopped || unrun != stopped {
		t.Fatalf("the 6ca8f1c4 store reads the two stopped claims as %q and %q and the claim retired with no stop as %q, want the stops alike and unlike it",
			stopped, unrun, unstopped)
	}
	if err := convertAtBoot(testwait.Context(t), t, dsn, project); err != nil {
		t.Fatalf("convert the 6ca8f1c4 store: %v", err)
	}
	if got := readFact(t, old, stopOf(unrunStopClaimToken)); got == unrun {
		t.Fatalf("the converted store reads the stopped claim as %q, the reading the downgrade must put back, so this check cannot fail", got)
	}
	execAll(t, old, `delete from outbox where id in (2102, 2112)`,
		`update claims set last_start_row = 2102 where token = '`+claimsStopToken+`'`,
		`update claims set last_start_row = 2112 where token = '`+unstoppedClaimToken+`'`,
		`update issues set status = 'done' where key in ('LEGION-620', 'LEGION-621', 'LEGION-622')`)

	result := downgradeOf(t, old, project)

	if result.Status != Downgraded {
		t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
	}
	gotStopped, gotUnstopped, gotUnrun := oneRow(t, old, stopOf(claimsStopToken)), oneRow(t, old, stopOf(unstoppedClaimToken)),
		oneRow(t, old, stopOf(unrunStopClaimToken))
	if gotUnrun != unrun {
		t.Errorf("after the downgrade the claims stop whose later start waits reads %q, want %q as the 6ca8f1c4 store stopped it", gotUnrun, unrun)
	}
	if gotUnstopped == stopped {
		t.Fatalf("after the downgrade the claim retired with no stop reads %q, the stop's own reading, so this check cannot fail", gotUnstopped)
	}
	if gotStopped != gotUnstopped {
		t.Errorf("after the downgrade the claims stop whose later start ran reads %q, want %q as the claim retired with no stop reads: its stop %q is spent",
			gotStopped, gotUnstopped, stopped)
	}
}

const reheldMergeSeed = `
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, held_from, repo, github_repo, default_branch)
values ('LEGION-941', 'LEGION-941', 'LEGION', 'a held merge', 'held', 1, 'in_progress', 'R941', 1, 'merging', 'acme/widgets', 'acme/widgets', 'main');
insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
values ('LEGION-941', 1, 1, 'owner', 'plan-legion-941', 'legion-legion-legion-941-architect', '2026-12-19T06:00:00Z');
insert into plan_tasks (issue, generation, task, plan_version, block_text, state, hold_reason, running_kind, position, branch)
values ('LEGION-941', 1, 'a', 1, 'Make the change.', 'held', '', 'merge', 0, 'legion/LEGION-941');
insert into plan_steps (issue, generation, task, position, role, type, agent)
values ('LEGION-941', 1, 'a', 1, 'implementer', 'implementation', 'implementer'),
  ('LEGION-941', 1, 'a', 2, 'reviewer', 'review', 'reviewer');
insert into step_starts (issue, task, kind, place, starts, claim, run, generation, entry, branch, role, entry_task, started_at, pr_repo, pr_number)
values ('LEGION-941', 'a', 'merge', 0, 1, 'legion-legion-legion-941-merger', 'open', 1, 3, 'legion/LEGION-941', 'merger', 'Merge it.',
  '2026-12-20T08:00:00Z', 'acme/widgets', 941);
insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, fix_attempts, blocked_attempts, check_runs,
  generation, snapshot, head_counted, state)
values ('LEGION-941', 'acme/widgets', 941, 'legion/LEGION-941', '0123456789abcdef', '2026-12-20T08:00:00Z', '[]', 0, 0, '[]', 1,
  '', '', 'open');`

const (
	heldMergeOf = `select (select state || '/' || hold_reason from plan_tasks where issue = 'LEGION-941' and task = 'a') || ' ' ||
		(select phase || '/' || coalesce(held_from, '-') from issues where key = 'LEGION-941')`
	startsOfHeldMerge = `select coalesce(string_agg(coalesce(payload->>'role', '') || ':' || coalesce(payload->>'planTask', ''), ',' order by id), 'none')
		from outbox where issue = 'LEGION-941' and kind = 'supervise' and payload->>'op' = 'start'`
)

// The downgrade deletes the start 20261223231252 queued for a task held at its merge, once it holds
// that task again for the person whose hold still stands: 6ca8f1c4 reads the task held, its issue
// at its held phase, and no start queued for it, as on the 6ca8f1c4 store. Its control is the
// converted store, which queued the merger's start for the task.
func TestTheDowngradeDeletesTheStartTheUpgradeQueuedForATaskItHoldsAgain(t *testing.T) {
	t.Parallel()
	const project = "INVREHELD"
	old, dsn := sOldStore(t)
	execAll(t, old, reheldMergeSeed)
	held, starts := oneRow(t, old, heldMergeOf), oneRow(t, old, startsOfHeldMerge)
	if err := convertAtBoot(testwait.Context(t), t, dsn, project); err != nil {
		t.Fatalf("convert the 6ca8f1c4 store: %v", err)
	}
	if got := oneRow(t, old, startsOfHeldMerge); got == starts {
		t.Fatalf("the converted store reads the starts queued for the held task as %q, as the 6ca8f1c4 store did, so this check cannot fail", got)
	}

	result := downgradeOf(t, old, project)

	if result.Status != Downgraded {
		t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
	}
	if got := oneRow(t, old, heldMergeOf); got != held {
		t.Errorf("after the downgrade the held merge reads %q, want %q as the 6ca8f1c4 store held it", got, held)
	}
	if got := oneRow(t, old, startsOfHeldMerge); got != starts {
		t.Errorf("after the downgrade the starts queued for the held task read %q, want %q as on the 6ca8f1c4 store", got, starts)
	}
}
