package store

import (
	"strings"
	"testing"
)

const ciFixesVersion = 20261222040539

func TestTheCIFixesMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, ciFixesVersion-1)
	execAll(t, store,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-208', 'LEGION-208', 'LEGION', 'Run the checks', 'testing', 1, 'in_progress', 'A', 1)`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-208', 1, 1, 'owner', 'plan', 'owner', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, step_wait, step_wait_since) values
			('LEGION-208', 1, 'repair', 1, 'Implement the change', 'running', 'step', 1, '', null),
			('LEGION-208', 1, 'test', 1, 'Test the change', 'running', 'step', 1, 'agent', now())`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
			('supervise', 'LEGION-208', '{"op":"start","tree":"LEGION-208","role":"implementer","task":"Repair the build","planTask":"repair","generation":1,"entry":1}', 0, now(), ''),
			('supervise', 'LEGION-208', '{"op":"start","tree":"LEGION-208","role":"tester","task":"Run the tests","planTask":"test","generation":1,"entry":2}', 0, now(), ''),
			('step_record', 'LEGION-208', '{"id":"step-1","task":"repair","step":1,"kind":"step","role":"implementer","type":"implementation","agent":"implementer","generation":1}', 0, now(), ''),
			('merge_queue_read', 'LEGION-208', '{"number":7,"head":"abc"}', 0, now(), ''),
			('merge_queue_removal', 'LEGION-208', '{"number":7,"head":"abc","unread":true}', 0, now(), ''),
			('notice', 'LEGION-208', '{"kind":"held","role":"tester","reason":"escalated"}', 0, now(), ''),
			('testing_wait_bound', 'LEGION-208', '{"task":"test","entry":2,"completed_at":"2026-12-15T00:00:00Z","record":"test-1","serial":3,"tested":"abc"}', 0, now(), '')`,
	)
	before := databaseState(t, store)
	block := wayBackOf(t, ciFixesVersion, "the release that starts a repair when a CI job fails")
	backExtra, backMissing, againExtra, againMissing := roundTrip(t, store, ciFixesVersion, block)
	if len(backExtra)+len(backMissing) != 0 {
		t.Fatalf("the way back changed rows written by the earlier release or its schema: extra %q; missing %q", backExtra, backMissing)
	}
	if len(againExtra)+len(againMissing) != 0 {
		t.Fatalf("reapplying the migration changed its original result: extra %q; missing %q", againExtra, againMissing)
	}
	after := databaseState(t, store)

	execAll(t, store,
		`update plan_tasks set step_wait = 'ci', step_wait_since = now(),
			ci_fix = '{"head":"abc","checks":["build"]}', ci_branch_head = 'abc', ci_branch_pushed_at = now(), start_commit = 'abc'
			where issue = 'LEGION-208' and task = 'repair'`,
		`update outbox set payload = payload || '{"ciFix":{"repo":"acme/widgets","head":"abc","checks":["build"]}}'::jsonb
			where issue = 'LEGION-208' and kind = 'supervise' and payload->>'planTask' = 'repair'`,
		`update outbox set payload = payload || '{"noAdopt":true}'::jsonb
			where issue = 'LEGION-208' and kind = 'supervise' and payload->>'planTask' = 'test'`,
		`update outbox set payload = payload || '{"fixCheck":"build","fixChecks":["build","lint"]}'::jsonb
			where issue = 'LEGION-208' and kind = 'step_record'`,
		`update outbox set payload = payload || '{"reason":"check failed"}'::jsonb
			where issue = 'LEGION-208' and kind in ('merge_queue_read', 'merge_queue_removal')`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
			('notice', 'LEGION-208', '{"kind":"ci-failed","reason":"The build failed at abc"}', 0, now(), ''),
			('testing_wait_bound', 'LEGION-208', '{"task":"repair","entry":1,"completed_at":"2026-12-15T00:00:00Z","record":"","serial":0,"tested":"abc","fix_check":"build","generation":1}', 0, now(), '')`,
	)

	const clearWait = "update plan_tasks set step_wait = '', step_wait_since = null where step_wait = 'ci';"
	prefix, suffix, ok := strings.Cut(block, clearWait)
	if !ok {
		t.Fatal("cannot plant the control: the way back has no CI wait reset to omit")
	}
	if err := runWayBack(t, store, prefix+suffix); !refusedBy(err, "23514", "plan_tasks_step_wait_check") {
		t.Fatalf("control: way back that leaves a CI wait = %v, want plan_tasks_step_wait_check violation", err)
	}

	if err := runWayBack(t, store, block); err != nil {
		t.Fatalf("run the way back with CI repair state queued: %v", err)
	}
	if extra, missing := shapeDiff(databaseState(t, store), before); len(extra)+len(missing) != 0 {
		t.Fatalf("after the way back with CI repair state queued: extra %q; missing %q", extra, missing)
	}
	if applied := migrateThrough(t, store, ciFixesVersion); applied != 1 {
		t.Fatalf("roll forward applied %d migrations, want %d alone", applied, ciFixesVersion)
	}
	if extra, missing := shapeDiff(databaseState(t, store), after); len(extra)+len(missing) != 0 {
		t.Fatalf("after rolling forward with the cleaned rows: extra %q; missing %q", extra, missing)
	}
}
