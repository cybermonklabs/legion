-- Name the columns of the retained task, phase and run views.
-- 20261225051501 made the views with t.*, p.* and r.*. PostgreSQL expands a star
-- when it makes a view, so each view kept the columns its table had at that time.
-- A store that took a later column first had that column in its view, and a store
-- that took it later did not. Also, a way back could not drop an older column of
-- plan_tasks or phases, because the view depended on it (SQLSTATE 2BP01).
-- Each view now names its columns. The columns that a way back or a later
-- migration can take away or add (plan_tasks.ended_unmerged, verifying_over,
-- does_not_merge and legacy_join_evidence, and phases.reviewed_head) are read from
-- the whole row, so the view depends on none of them. When the table has no such
-- column, the view gives the column's default.
--
-- Run the way back with the daemon stopped. It makes the views again with the
-- columns that 20261225051501 gave them on a store that took the migrations in order.
--
-- begin;
-- do $restore$
-- begin
--   if not exists (select 1 from schema_version where version = 20261227132906) then
--     return;
--   end if;
--   drop view retained_tasks, retained_phases, retained_runs;
--   create view retained_tasks as select t.issue, t.generation, t.task, t.plan_version, t.block_text, t.needs, t.merges,
--     t.steps_by_default, t.state, t.stopped_reason, t.running_kind, t.pass, t.backward_moves, t.branch, t.join_conflicts,
--     t.hold_reason, t.step_wait, t.step_wait_since, t.start_reason, t.step_wait_from, t.start_report, t.start_task,
--     t.start_moved_back, t.join_unmerged, t.join_attempt, t.start_readmission, t.passed_head, t.joined_head, t.joined_inputs,
--     t.legacy_phase_counts, t.hold_origin_unknown, t.start_pull_known, t.start_pull_repo, t.start_pull_number, t.start_first,
--     t.agent_wait_effect, t.start_fresh, t.block_id, t.ended_unmerged, t.verifying_over, t.does_not_merge, t.progress,
--     (t.progress).position, (t.progress).join_reported, (t.progress).join_return_to
--     from plan_tasks t;
--   create view retained_phases as select p.issue, p.role, p.claim, p.handoff_commit, p.verdict, p.decision, p.summary,
--     p.completed_at, p.merge_note, p.pass, p.handoff_record, p.handoff_version, p.backward_moves, p.entry, p.entry_task,
--     p.entry_raised_at, p.entry_moved_back, p.entry_from, p.entry_given_task, p.entry_given_entry, p.entry_given_generation,
--     p.reviewed_head, p.entry_awaiting, p.reviewed_heads, p.handoff_report, p.handoff_session, p.source,
--     (p.source).step_task, (p.source).step_place
--     from phases p;
--   create view retained_runs as select r.issue, r.task, r.kind, r.claim, r.started_at, r.run, r.record, r.start_totals,
--     r.owner_told_launch, r.owner_told_session, r.owner_notice_ended_at, r.generation, r.entry, r.entry_task, r.given_task,
--     r.entry_from, r.entry_moved_back, r.plan_artifact, r.plan_version, r.branch, r.pr_repo, r.pr_number, r.role,
--     r.start_commit, r.end_commit, r.declared_wait, r.given_pull_known, r.given_pull_repo, r.given_pull_number, r.block_id,
--     r.attempt, (r.attempt).place, (r.attempt).starts
--     from step_starts r;
--   delete from schema_version where version = 20261227132906;
-- end $restore$;
-- commit;

drop view retained_tasks, retained_phases, retained_runs;

create view retained_tasks as select t.issue, t.generation, t.task, t.plan_version, t.block_text, t.needs, t.merges,
  t.steps_by_default, t.state, t.stopped_reason, t.running_kind, t.pass, t.backward_moves, t.branch, t.join_conflicts,
  t.hold_reason, t.step_wait, t.step_wait_since, t.start_reason, t.step_wait_from, t.start_report, t.start_task,
  t.start_moved_back, t.join_unmerged, t.join_attempt, t.start_readmission, t.passed_head, t.joined_head, t.joined_inputs,
  t.legacy_phase_counts, t.hold_origin_unknown, t.start_pull_known, t.start_pull_repo, t.start_pull_number, t.start_first,
  t.agent_wait_effect, t.start_fresh, t.block_id,
  coalesce((to_jsonb(t) ->> 'ended_unmerged')::boolean, false) as ended_unmerged,
  coalesce((to_jsonb(t) ->> 'verifying_over')::boolean, false) as verifying_over,
  coalesce((to_jsonb(t) ->> 'does_not_merge')::boolean, false) as does_not_merge,
  t.progress, (t.progress).position, (t.progress).join_reported, (t.progress).join_return_to,
  coalesce(to_jsonb(t) ->> 'legacy_join_evidence', '') as legacy_join_evidence
  from plan_tasks t;

create view retained_phases as select p.issue, p.role, p.claim, p.handoff_commit, p.verdict, p.decision, p.summary,
  p.completed_at, p.merge_note, p.pass, p.handoff_record, p.handoff_version, p.backward_moves, p.entry, p.entry_task,
  p.entry_raised_at, p.entry_moved_back, p.entry_from, p.entry_given_task, p.entry_given_entry, p.entry_given_generation,
  coalesce(to_jsonb(p) ->> 'reviewed_head', '') as reviewed_head,
  p.entry_awaiting, p.reviewed_heads, p.handoff_report, p.handoff_session, p.source,
  (p.source).step_task, (p.source).step_place
  from phases p;

create view retained_runs as select r.issue, r.task, r.kind, r.claim, r.started_at, r.run, r.record, r.start_totals,
  r.owner_told_launch, r.owner_told_session, r.owner_notice_ended_at, r.generation, r.entry, r.entry_task, r.given_task,
  r.entry_from, r.entry_moved_back, r.plan_artifact, r.plan_version, r.branch, r.pr_repo, r.pr_number, r.role,
  r.start_commit, r.end_commit, r.declared_wait, r.given_pull_known, r.given_pull_repo, r.given_pull_number, r.block_id,
  r.attempt, (r.attempt).place, (r.attempt).starts
  from step_starts r;
