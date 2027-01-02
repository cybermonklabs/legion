package store

import (
	"slices"
	"testing"
)

func TestNativeRetroWayBackLeavesTheVerifiedCloseAndOriginalLaunch(t *testing.T) {
	t.Parallel()
	const version = 20270102004629
	const ended = "2026-12-01 12:00:00+00"
	const closed = "2026-12-01 12:01:00+00"
	st := migratedStore(t)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq, closed_on_checks_at)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'Delivered root', 'done', 1, 'done', 'done', 'U', 1, '`+closed+`');
		insert into task_issue_custody (issue) values ('LEGION-208');
		insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, session, team_run, process_generation,
			execution_ended_at, retro_exited_at, retro_exit_observed_at, retro_finding_until, retro_finding_close_at)
			select issue, 'generated/retro/1/default/build', '5e47d783-29a0-4df2-9e4a-0774386524c5', 1,
				'legion-legion-legion-208-retro', 'original-retro', team_run, 2, '`+ended+`', null, '`+ended+`',
				'`+ended+`'::timestamptz + interval '30 minutes', '`+closed+`'
			from task_issue_custody where issue = 'LEGION-208';
		insert into native_retros_at_close (issue, closed_at, task_key, attempt, team_run, architect, session)
			select issue, '`+closed+`', task_key, attempt, team_run, 'legion-legion-legion-208-architect', 'original-architect'
			from task_agent_launches where issue = 'LEGION-208';
		insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, start_obligation)
			values ('legion-legion-legion-208-architect', 'legion', 'LEGION-208', 'LEGION-208', 'architect', 1, 'original-architect', '', 'idle',
				0, 0, 0, 0, '{"resumeSession":"original-architect","retroCloseAt":"2026-12-01T12:01:00Z","retroWakeBinding":"5e47d783-29a0-4df2-9e4a-0774386524c5","retroWakeCopyUntil":"2026-12-01T12:30:00Z"}'),
			('legion-legion-legion-208-tester', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 'tester', '', 'idle', 0, 0, 0, 0, '{}');
		insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, retro_close_at, retro_wake_binding, retro_wake_copy_until)
			values ('legion-legion-legion-208-architect', 'native-wake', 'Read the kept finding.', now(), '`+closed+`', '5e47d783-29a0-4df2-9e4a-0774386524c5', '2026-12-01T12:30:00Z'),
			('legion-legion-legion-208-tester', 'ordinary-task', 'Read the test result.', now(), null, null, null);
		insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
			('supervise', 'LEGION-208', '{"op":"start", "role":"architect", "retroWake":true, "retroCloseAt":"2026-12-01T12:01:00Z"}', 0, now(), ''),
			('agent_message', 'LEGION-208', '{"start":true,"of":{"request":{"op":"start","role":"architect","retroWake":true,"retroCloseAt":"2026-12-01T12:01:00Z"}}}', 0, now(), ''),
			('agent_message', 'LEGION-208', '{"start":true,"of":{"request":{"op":"start","role":"tester"}}}', 0, now(), ''),
			('linger_close', 'LEGION-208', '{"generation":1, "retroCloseAt":"2026-12-01T12:01:00Z", "retroWakeUntil":"2026-12-01T12:30:00Z"}', 0, now(), ''),
			('native_retro_exit_check', 'LEGION-208', '{"generation":2}', 0, now(), ''),
			('linger_close', 'LEGION-208', '{"generation":1}', 0, now(), '');`)

	execAll(t, st, wayBackOf(t, version, "the retained native retrospective at verified Close"))

	if got := rowsAsText(t, st, `select kind from outbox where issue = 'LEGION-208' order by id`); !slices.Equal(got, []string{"agent_message", "linger_close"}) {
		t.Fatalf("rollback left outbox kinds %v, want the ordinary start message and linger timer", got)
	}
	if got := rowsAsText(t, st, `select payload#>>'{of,request,role}' from outbox where kind = 'agent_message' and issue = 'LEGION-208'`); !slices.Equal(got, []string{"tester"}) {
		t.Fatalf("rollback kept the wrong command-mode start: %v", got)
	}
	if got := rowsAsText(t, st, `select delivery_id from pending_task_deliveries where claim_token like 'legion-legion-legion-208-%'`); !slices.Equal(got, []string{"ordinary-task"}) {
		t.Fatalf("rollback kept the wrong pending delivery: %v", got)
	}
	if got := rowsAsText(t, st, `select start_obligation::text from claims where token = 'legion-legion-legion-208-architect'`); !slices.Equal(got, []string{"{}"}) {
		t.Fatalf("rollback left native start authority on the architect's claim: %v", got)
	}
	if got := rowsAsText(t, st, `select status from issues where key = 'LEGION-208' and closed_on_checks_at = $1::text::timestamptz`, closed); !slices.Equal(got, []string{"done"}) {
		t.Fatalf("rollback changed the verified Close: %v", got)
	}
	if got := rowsAsText(t, st, `select session from task_agent_launches where issue = 'LEGION-208' and launch = 1 and execution_ended_at = $1::text::timestamptz`, ended); !slices.Equal(got, []string{"original-retro"}) {
		t.Fatalf("rollback changed the original launch or its end: %v", got)
	}
	if got := rowsAsText(t, st, `select (to_regclass('native_retros_at_close') is null and not exists (
		select 1 from information_schema.columns where (table_name, column_name) in (
		  ('pending_task_deliveries', 'retro_close_at'), ('pending_task_deliveries', 'retro_wake_binding'),
		  ('pending_task_deliveries', 'retro_wake_copy_until'),
		  ('task_agent_launches', 'retro_exited_at'),
		  ('task_agent_launches', 'retro_exit_observed_at'), ('task_agent_launches', 'retro_finding_until'),
		  ('task_agent_launches', 'retro_finding_close_at'))
	) and not exists (select 1 from schema_version where version = $1))::text`, version); !slices.Equal(got, []string{"true"}) {
		t.Fatalf("rollback did not remove the association, delivery field and migration record: %v", got)
	}
}
