-- Force start decisions and run permit cutovers are written under the admission pass's
-- exclusive barrier. A refusal can refer to an issue that is not in the daemon's store,
-- and the cutover seeds multiple trees, so neither write is scoped to one tree.
--
-- The way back drops the four triggers before the tree fence's function and deletes this
-- migration's version row. It runs twice with no error.
--
-- begin;
-- drop trigger if exists force_start_decisions_tree_fence on force_start_decisions;
-- drop trigger if exists force_start_decisions_truncate_fence on force_start_decisions;
-- drop trigger if exists run_permit_cutovers_tree_fence on run_permit_cutovers;
-- drop trigger if exists run_permit_cutovers_truncate_fence on run_permit_cutovers;
-- delete from schema_version where version = 20261223112510;
-- commit;
create trigger force_start_decisions_tree_fence after insert or update or delete on force_start_decisions
  for each row execute function legion_tree_fence('exclusive');
create trigger force_start_decisions_truncate_fence before truncate on force_start_decisions
  for each statement execute function legion_tree_fence();
create trigger run_permit_cutovers_tree_fence after insert or update or delete on run_permit_cutovers
  for each row execute function legion_tree_fence('exclusive');
create trigger run_permit_cutovers_truncate_fence before truncate on run_permit_cutovers
  for each statement execute function legion_tree_fence();
