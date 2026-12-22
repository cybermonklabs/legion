-- Run the way back with every daemon sharing the database stopped, in recorded migration order.
-- Convert the new reasons to reported defects for the old release; keep the commits and history.
--
-- begin;
-- drop index defects_live_unmerged_head;
-- update defects set merged_at = null, carried_by = null
--     where kind = 'unmerged_head' and merged_at is not null and withdrawn_at is null and unmerged_head_proved_at is null;
-- update defects set kind = 'defect' where kind = 'unmerged_head';
-- alter table defects drop column unmerged_task, drop column unmerged_head_proved_at;
-- alter table defects drop constraint if exists defects_kind_check;
-- alter table defects add constraint defects_kind_check check (kind in ('check', 'production', 'defect', 'request'));
-- delete from schema_version where version = 20261221213720;
-- commit;
alter table defects drop constraint defects_kind_check;
alter table defects add constraint defects_kind_check check (kind in ('check', 'production', 'defect', 'request', 'unmerged_head'));
alter table defects add column unmerged_task text not null default '', add column unmerged_head_proved_at timestamptz;
create unique index defects_live_unmerged_head on defects (issue, head)
    where kind = 'unmerged_head' and withdrawn_at is null and unmerged_head_proved_at is null;
