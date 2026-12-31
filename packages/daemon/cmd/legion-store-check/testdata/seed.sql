begin;
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, issue_state, hold_reason, held_from, repo, default_branch, github_repo, dispatch_status) values
  ('FIX-1', 'FIX-1', 'FIX', 'runs', 'implementing', 1, 'in_progress', 'a', 11, 'admitted', null, null, 'acme/widgets', 'main', 'acme/widgets', 'in_progress'),
  ('FIX-2', 'FIX-2', 'FIX', 'done', 'done', 1, 'done', 'b', 12, 'done', null, null, 'acme/widgets', 'main', 'acme/widgets', 'done'),
  ('FIX-3', 'FIX-3', 'FIX', 'parked', 'admitted', 1, 'icebox', 'c', 13, 'admitted', null, null, 'acme/widgets', 'main', 'acme/widgets', 'icebox'),
  ('FIX-4', 'FIX-4', 'FIX', 'held for its children', 'implementing', 1, 'in_progress', 'd', 14, 'admitted', null, null, 'acme/widgets', 'main', 'acme/widgets', 'in_progress'),
  ('FIX-5', 'FIX-5', 'FIX', 'paused', 'reviewing', 1, 'in_progress', 'e', 15, 'admitted', null, null, 'acme/widgets', 'main', 'acme/widgets', 'in_progress');
insert into dispatch_issues (key, project, status, blockers, dispatch_seq, parent, labels, rank)
  select key, project, status, '{}', last_dispatch_seq, '', '{legion}', rank from issues;
insert into slots (issue, index, admitted_at) values ('FIX-1', 0, '2026-12-20 00:00:00+00');
insert into tree_lifecycles (project, tree, epoch, authority) select 'fix', key, 1, 'workflow' from issues;

insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
  select key, 1, 1, 'default', 'a-' || key, 'seed', '2026-12-20 00:00:00+00' from issues where key <> 'FIX-3';
insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, hold_reason, steps_by_default) values
  ('FIX-1', 1, 'default', 1, 'build it', 'running', 'step', 2, '', true),
  ('FIX-2', 1, 'default', 1, 'built', 'done', '', 0, '', true),
  ('FIX-4', 1, 'default', 1, 'wait for it', 'held', '', 0, 'children', true),
  ('FIX-5', 1, 'default', 1, 'review it', 'running', 'step', 4, '', true);
insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
  select i.key, 1, 'default', s.position, s.role, s.type, '', s.role
  from issues i cross join (values (1, 'planner', 'planning'), (2, 'implementer', 'implementation'), (3, 'tester', 'testing'), (4, 'reviewer', 'review')) as s(position, role, type)
  where i.key in ('FIX-1', 'FIX-2', 'FIX-4', 'FIX-5');

insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by, locator) values
  ('legion-fix-fix-1-implementer', 'fix', 'FIX-1', 'FIX-1', 'implementer', 1, 'session-1', 'file-1', 'idle', 0, 0, 0, 0, '', '{"runtime":"tmux","claim":"legion-fix-fix-1-implementer","incarnation":"i-1","tmux":{"window":"@1","pane":"%1"}}'),
  ('legion-fix-fix-1-planner', 'fix', 'FIX-1', 'FIX-1', 'planner', 1, 'session-2', 'file-2', 'retired', 0, 0, 0, 0, '', null),
  ('legion-fix-fix-1-architect', 'fix', 'FIX-1', 'FIX-1', 'architect', 1, 'session-3', 'file-3', 'suspended', 0, 0, 0, 0, 'daemon', '{"runtime":"tmux","claim":"legion-fix-fix-1-architect","incarnation":"i-3","tmux":{"window":"@3","pane":"%3"}}'),
  ('legion-fix-fix-1-tester', 'fix', 'FIX-1', 'FIX-1', 'tester', 1, 'session-4', 'file-4', 'suspended', 0, 0, 0, 0, 'project_release', null),
  ('legion-fix-fix-2-implementer', 'fix', 'FIX-2', 'FIX-2', 'implementer', 1, 'session-5', 'file-5', 'retired', 0, 0, 0, 0, '', null),
  ('legion-fix-fix-3-planner', 'fix', 'FIX-3', 'FIX-3', 'planner', 1, 'session-6', 'file-6', 'suspended', 0, 0, 0, 0, 'operator', null),
  ('legion-fix-fix-5-reviewer', 'fix', 'FIX-5', 'FIX-5', 'reviewer', 1, 'session-7', 'file-7', 'suspended', 0, 0, 0, 0, 'released', null),
  ('legion-fix-fix-5-implementer', 'fix', 'FIX-5', 'FIX-5', 'implementer', 1, 'session-8', 'file-8', 'launch_uncertain', 0, 0, 0, 0, '', null);
update claims set serving_generation = 1, served_entry = 1, given_entry = 1 where role <> 'architect';
insert into step_starts (issue, task, kind, place, starts, claim, started_at, run, generation, entry, branch, role, entry_task) values
  ('FIX-1', 'default', 'step', 1, 1, 'legion-fix-fix-1-planner', '2026-12-20 01:00:00+00', 'ended', 1, 1, 'legion/FIX-1', 'planner', 'plan it'),
  ('FIX-1', 'default', 'step', 2, 1, 'legion-fix-fix-1-implementer', '2026-12-20 02:00:00+00', 'open', 1, 1, 'legion/FIX-1', 'implementer', 'build it'),
  ('FIX-2', 'default', 'step', 2, 1, 'legion-fix-fix-2-implementer', '2026-12-18 02:00:00+00', 'ended', 1, 1, 'legion/FIX-2', 'implementer', 'built'),
  ('FIX-5', 'default', 'step', 4, 1, 'legion-fix-fix-5-reviewer', '2026-12-21 02:00:00+00', 'open', 1, 1, 'legion/FIX-5', 'reviewer', 'review it');
insert into phases (issue, role, claim, handoff_commit, verdict, summary, completed_at, step_task, step_place, entry, entry_task) values
  ('FIX-1', 'planner', 'legion-fix-fix-1-planner', '', '', 'planned', '2026-12-20 02:00:00+00', 'default', 1, 1, 'plan it'),
  ('FIX-1', 'implementer', 'legion-fix-fix-1-implementer', '', '', '', '0001-01-01 00:00:00+00', 'default', 2, 1, 'build it'),
  ('FIX-2', 'implementer', 'legion-fix-fix-2-implementer', '1111111111111111111111111111111111111111', '', 'built', '2026-12-18 03:00:00+00', 'default', 2, 1, 'built');
insert into pull_requests (issue, repo, number, branch, base, head_sha, head_updated_at, failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state) values
  ('FIX-1', 'acme/widgets', 101, 'legion/FIX-1', 'main', '2222222222222222222222222222222222222222', '2026-12-20 03:00:00+00', '[]', 0, 0, '[]', 1, '', '', 'open'),
  ('FIX-2', 'acme/widgets', 102, 'legion/FIX-2', 'main', '1111111111111111111111111111111111111111', '2026-12-18 03:00:00+00', '[]', 0, 0, '[]', 1, '', '', 'merged');
insert into run_retros (issue, generation, tree, started_at) values ('FIX-1', 1, 'FIX-1', '2026-12-20 00:00:00+00');

insert into project_pauses (id, project, began_at, by_kind, by_session, reason) values (1, 'FIX', '2026-12-22 00:00:00+00', 'operator', '', 'the move');
insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at) values
  (1, 'FIX', 'legion-fix-fix-5-reviewer', 'FIX-5', 'reviewer', '2026-12-22 00:00:00+00');
insert into pod_wake_backstops (project, issue, role, due_at, claim, fired) values
  ('fix', 'FIX-1', 'tester', '2026-12-20 00:00:00+00', 'legion-fix-fix-1-tester', true);
insert into listener_reports (project, ready_at) values ('fix', '2026-12-20 00:00:00+00');
insert into pod_releases (project, issue, generation, roles, at, claims) values
  ('fix', 'FIX-2', 1, 'implementer', '2026-12-18 05:00:00+00', 'legion-fix-fix-2-implementer');
insert into check_states (issue, repo, head, check_id, state, dispatch_seq) values
  ('FIX-1', 'acme/widgets', '2222222222222222222222222222222222222222', 'c1', 'yes', 5);

insert into processed_events (source, event_id, processed_at)
  select 'dispatch', 'event-' || n, '2026-12-20 00:00:00+00' from generate_series(1, 2000) n;
insert into daemon_boot (project, started_at) values ('FIX', '2026-12-20 00:00:00+00');
insert into leader (project, epoch, boot) values ('FIX', 4, 1);
insert into core_obligation_tables (core, project, now, state) values ('workflow', 'FIX', 1,
  '{"Table":{"Entries":[{"ID":{"Kind":"step","Subject":"FIX-1/default/2/implementer/1","Episode":1},"Owner":"","Created":1,"WorkPoint":2,"AlertPoint":3,"OutagePoint":4,"Deadline":5,"WorkDue":false,"OwnerTold":false,"Alerted":false,"Outage":0}],"Highest":[{"Kind":"step","Subject":"FIX-1/default/2/implementer/1","Episode":1}],"LastEffect":3,"LastOutage":0},"Issues":null}');
insert into core_live_obligations (core, project, issue, generation, kind, subject, episode) values ('workflow', 'FIX', 'FIX-1', 1, 'step', 'FIX-1/default/2/implementer/1', 1);
insert into core_subjects (core, subject, now, minted) values ('workflow', 'FIX-1', 1, 1);
insert into core_effects (core, subject, id, kind, effect) values ('workflow', 'FIX-1', 1, 'owe_entry',
  '{"Part":"workflow","Issue":"FIX-1","Workflow":{"ID":1,"Kind":"owe_entry","Owe":{"Claim":"legion-fix-fix-1-implementer","Task":"default","Place":2,"Role":"implementer","Entry":1}}}');

insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
  (1001, 'dispatch_message', 'FIX-1', '{"body":"a queued message"}', 0, '2026-12-23 00:00:00+00', ''),
  (1002, 'role_message', 'FIX-1', '{"role":"architect","body":"a queued role message"}', 0, '2026-12-23 00:00:00+00', ''),
  (1003, 'agent_message', 'FIX-1', '{"role":"implementer","session":"session-1","text":"a queued agent message"}', 0, '2026-12-23 00:00:00+00', ''),
  (1004, 'supervise', 'FIX-1', '{"op":"start","tree":"FIX-1","role":"implementer","generation":1}', 0, '2026-12-23 00:00:00+00', ''),
  (1005, 'supervise', 'FIX-1', '{"op":"suspend","tree":"FIX-1","role":"tester","generation":1}', 0, '2026-12-23 00:00:00+00', ''),
  (1007, 'controller_notice', 'FIX-1', '{"kind":"provider-errors","role":"implementer","reason":"a run of errors"}', 0, '2026-12-23 00:00:00+00', ''),
  (1008, 'core_point', 'FIX-1', '{"core":"workflow","project":"FIX","id":1,"due":2,"obligation":{"kind":"step","subject":"FIX-1/default/2/implementer/1","episode":1},"point":"work"}', 0, '2026-12-23 00:00:00+00', ''),
  (1009, 'claim_release', 'FIX-1', '{"session":"session-1"}', 0, '2026-12-23 00:00:00+00', '');
select setval('outbox_id_seq', 5000);
commit;
