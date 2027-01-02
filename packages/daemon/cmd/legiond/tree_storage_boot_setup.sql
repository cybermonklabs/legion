begin;
insert into issues (key, tree, project, title, phase, generation, tree_generation, status, rank, last_dispatch_seq, issue_state, memory_carried)
values
  ('FIX-1', 'FIX-1', 'FIX', 'former root', 'planning', 2, 2, 'in_progress', 'a', 11, 'admitted', true),
  ('FIX-9', 'FIX-9', 'FIX', 'new root', 'planning', 4, 4, 'in_progress', 'c', 13, 'admitted', false),
  ('FIX-2', 'FIX-1', 'FIX', 'moved work', 'implementing', 7, 2, 'in_progress', 'b', 12, 'admitted', false);
insert into experiment_assignments (issue_key, experiment, unit, variant, mode, carried)
values ('FIX-1', 'memory', 'tree', '', '', true);
insert into dispatch_issue_refills (project, marked_at, refilled_at)
values ('FIX', to_timestamp(10), to_timestamp(20)), ('NEW', to_timestamp(30), null);
insert into children_first_notices (issue, tree, generation, told_at)
values ('FIX-1', 'FIX-1', 2, to_timestamp(31));
insert into architect_stalled_notices (issue, tree, generation, arm, told_at)
values ('FIX-1', 'FIX-1', 2, 'observe', to_timestamp(32));
insert into tree_lifecycles (project, tree, epoch, authority, updated_at)
values ('fix', 'FIX-1', 2, 'workflow', to_timestamp(33));
insert into child_release_retries (issue, dispatch_seq, attempts, next_at, exhausted)
values ('FIX-2', 83, 2, to_timestamp(1000), false), ('FIX-999', 91, 3, to_timestamp(1100), true);
select exists (select 1 from information_schema.columns
  where table_schema = 'public' and table_name = 'step_starts' and column_name = 'place') as legacy_step_layout
\gset
\if :legacy_step_layout
insert into step_starts (issue, task, kind, place, starts, claim, started_at, run, generation, entry, role, branch)
values ('FIX-2', 'default', 'step', 2, 3, 'legion-fix-fix-2-implementer', to_timestamp(700), 'open', 7, 1, 'implementer', 'legion/FIX-2');
\else
insert into step_starts (issue, task, kind, attempt, claim, started_at, run, generation, entry, role, branch)
values ('FIX-2', 'default', 'step', row(2, 3), 'legion-fix-fix-2-implementer', to_timestamp(700), 'open', 7, 1,
        'implementer', 'legion/FIX-2');
\endif
insert into step_starts_rollback (issue, tree, witness, taken_at)
select 'FIX-2', 'FIX-1', step_run_witness('FIX-2', 'FIX-1'), to_timestamp(900);
update issues set tree = 'FIX-9' where key = 'FIX-2';
commit;
