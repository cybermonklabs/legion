-- A roster read can remember grants for several local teams in one write.
-- The source issue on a grant belongs to another project.
--
-- begin;
-- drop trigger if exists task_outside_grants_tree_fence on task_outside_grants;
-- drop trigger if exists task_outside_grants_truncate_fence on task_outside_grants;
-- delete from schema_version where version = 20261226061849;
-- commit;
create trigger task_outside_grants_tree_fence after insert or update or delete on task_outside_grants
  for each row execute function legion_tree_fence();
create trigger task_outside_grants_truncate_fence before truncate on task_outside_grants
  for each statement execute function legion_tree_fence();
