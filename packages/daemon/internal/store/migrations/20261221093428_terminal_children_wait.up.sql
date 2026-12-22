-- A terminal child wait names the saved unentered retro or merge. The start can
-- reconstruct its work from the final step reports, so its text and reason can
-- be empty. The shape constraint still requires the owner and start together.
--
-- begin;
-- do $$
-- declare waiting text;
-- begin
--   select key into waiting from issues
--     where children_wait_start in ('retro', 'merging') order by key limit 1;
--   if found then
--     raise exception 'issue % has a terminal child wait the older daemon cannot return; let the current daemon return the held start before rolling back', waiting;
--   end if;
-- end $$;
-- alter table issues drop constraint issues_children_wait_task_check,
--   drop constraint issues_children_wait_reason_check,
--   add constraint issues_children_wait_task_check check (children_wait_task <> ''),
--   add constraint issues_children_wait_reason_check check (children_wait_reason <> '');
-- delete from schema_version where version = 20261221093428;
-- commit;

alter table issues drop constraint issues_children_wait_task_check,
  drop constraint issues_children_wait_reason_check,
  add constraint issues_children_wait_task_check
    check (children_wait_task <> '' or children_wait_start in ('retro', 'merging')),
  add constraint issues_children_wait_reason_check
    check (children_wait_reason <> '' or children_wait_start in ('retro', 'merging'));
