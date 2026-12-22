-- An earlier daemon cannot carry out or release a recorded sub-owner run.
-- Stop the daemons before running the way back. If it refuses, keep the current release.
--
-- begin;
-- do $$ begin
--   if exists (select 1 from phases where role = 'sub-owner') then
--     raise exception 'cannot roll back while phases contains a sub-owner row';
--   end if;
--   if exists (select 1 from claims where role = 'sub-owner') then
--     raise exception 'cannot roll back while claims contains a sub-owner row';
--   end if;
--   if exists (select 1 from issue_releases where role = 'sub-owner') then
--     raise exception 'cannot roll back while issue_releases contains a sub-owner row';
--   end if;
-- end $$;
-- alter table phases drop constraint phases_role_check,
--   add constraint phases_role_check check (
--     role ~ '^[a-z][a-z0-9-]{0,31}$' and role not in ('controller', 'sub-owner'));
-- alter table claims drop constraint claims_role_check,
--   add constraint claims_role_check check (
--     role = 'controller' or (role ~ '^[a-z][a-z0-9-]{0,31}$' and role <> 'sub-owner'));
-- alter table issue_releases drop constraint issue_releases_role_check,
--   add constraint issue_releases_role_check check (
--     (kind = 'idle' and role ~ '^[a-z][a-z0-9-]{0,31}$' and role not in ('controller', 'sub-owner'))
--     or (kind = 'unowned' and role = ''));
-- delete from schema_version where version = 20261222090754;
-- commit;
alter table phases drop constraint phases_role_check,
    add constraint phases_role_check check (role ~ '^[a-z][a-z0-9-]{0,31}$' and role <> 'controller');
alter table claims drop constraint claims_role_check,
    add constraint claims_role_check check (role ~ '^[a-z][a-z0-9-]{0,31}$');
alter table issue_releases drop constraint issue_releases_role_check,
    add constraint issue_releases_role_check check (
        (kind = 'idle' and role ~ '^[a-z][a-z0-9-]{0,31}$' and role <> 'controller')
        or (kind = 'unowned' and role = ''));
