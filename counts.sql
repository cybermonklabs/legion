-- The stored task counts that every issue of production has: nothing but the three count columns of issues and their stamps. By docs.TaskProgressDrift a count holds for the latest version of an issue's primary document, or for version 0 where it has none. A task needs a box, so where no text has one every count is 0 of 0. One box anywhere ends this, since then the server's own reader has to count.
\set ON_ERROR_STOP 1
begin;
set local session_replication_role = replica;
create temp table latest on commit drop as
  select i.key, coalesce(v.number, 0) as number, v.said ~ '\[[ xX]\]' as box from public.issues i left join public.artifacts a on a.issue_key = i.key and a.is_primary
    left join lateral (select v.number, coalesce(v.markdown, public.artifact_version_text(v.artifact_id, v.number)) as said from public.artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1) v on true;
do $$ begin if exists (select from latest where box) then raise exception '% primary documents hold a box, so their tasks have to be counted', (select count(*) from latest where box); end if; end $$;
update public.issues i set tasks_done = 0, tasks_total = 0, tasks_version = l.number from latest l where l.key = i.key;
insert into public.issue_task_progress_rules (issue_key, counted_version, rule) select key, number, 'paragraph-task-markers-v1' from latest
  on conflict (issue_key) do update set counted_version = excluded.counted_version, rule = excluded.rule;
delete from public.task_progress_owed;
commit;
vacuum analyze public.issues;
vacuum analyze public.issue_task_progress_rules;
select 'COUNTS', count(*), 'with a version', count(tasks_version), 'of a document', count(*) filter (where tasks_version > 0), 'stamped', (select count(*) from public.issue_task_progress_rules), 'owed', (select count(*) from public.task_progress_owed) from public.issues;
