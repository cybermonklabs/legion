-- 20261222043501_quiet_replacements.up.sql — the daemon's quiet replacement rows: one for each
-- issue whose pod may run an older image.
--
-- The daemon replaced a quiet pod on an older image from passes over every claim. That is now a
-- row with a due moment, and a timer that wakes at the earliest due moment (internal/daemon's
-- schedulePodUpdates, wakeDueQuiet). An event sets a row due at once: a write of a claim, or a
-- report of its session. A wake moves each row it judges to its next due moment, or to a retry
-- where what refused it passes with time, and deletes it only once its obligation is over.
--
-- quiet_replacements holds one row for each issue the daemon's start found a live claim of; pod
-- is the pod judged on an older image, empty until a wake judges it. pulls takes a new value of
-- one sequence at each write that sets a row due at once, so a wake moves or deletes only a row no
-- such write touched since it read it, and a row deleted and written again never repeats a value.
-- A row is of its issue's tree, so where the write fence stands (20261222035058_tree_fence) the
-- table takes its two triggers, as every table of tree state does.
--
-- The release before reads neither the table nor the sequence, so the way back drops them, and
-- the triggers with the table:
--
-- begin;
-- drop table quiet_replacements;
-- drop sequence deadline_pulls;
-- delete from schema_version where version = 20261222043501;
-- commit;
create sequence deadline_pulls;

create table quiet_replacements (
	project text not null,
	issue text not null,
	pod text not null default '',
	reasons text not null default '',
	due timestamptz not null,
	pulls bigint not null default nextval('deadline_pulls'),
	primary key (project, issue)
);

create index quiet_replacements_due on quiet_replacements (project, due);

do $$ begin
  if to_regprocedure('legion_tree_fence()') is not null then
    create trigger quiet_replacements_tree_fence after insert or update or delete on quiet_replacements
      for each row execute function legion_tree_fence('issue', 'issue');
    create trigger quiet_replacements_truncate_fence before truncate on quiet_replacements
      for each statement execute function legion_tree_fence();
  end if;
end $$;
