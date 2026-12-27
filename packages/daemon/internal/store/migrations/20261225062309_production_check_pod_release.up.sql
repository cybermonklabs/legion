-- Let pending production-check pod replacements finish before rolling back.
-- The earlier daemon cannot validate which check authorized those replacements.
--
-- begin;
-- do $$
-- begin
--     if to_regclass('issue_releases') is not null then
--         if exists (select 1 from issue_releases r where to_jsonb(r)->>'check_start_row' is not null) then
--             raise exception 'finish pending production-check pod replacements before rolling back';
--         end if;
--     end if;
-- end $$;
-- alter table if exists issue_releases drop column if exists check_start_row;
-- delete from schema_version where version = 20261225062309;
-- commit;

alter table if exists issue_releases add column check_start_row bigint;

alter table if exists issue_releases add constraint issue_releases_check_start_row_check
    check (check_start_row is null or (kind = 'unowned' and check_start_row > 0));
