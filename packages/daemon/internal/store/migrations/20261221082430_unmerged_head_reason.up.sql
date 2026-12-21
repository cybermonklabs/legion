-- A task's passed head that no merged pull request contains is a reason for a next change.
-- The previous release reads the reason as an ordinary defect and keeps the issue open.
--
-- Run the way back with every daemon sharing the database stopped, in recorded migration order.
-- Convert the new reasons to reported defects for the old release; keep the commits and history.
--
-- begin;
-- drop index defects_carried_unmerged_head;
-- update defects set kind = 'defect' where kind = 'unmerged_head';
-- alter table defects drop column unmerged_task;
-- alter table defects drop constraint if exists defects_kind_check;
-- alter table defects add constraint defects_kind_check check (kind in ('check', 'production', 'defect', 'request'));
-- delete from schema_version where version = 20261221082430;
-- commit;
alter table defects drop constraint defects_kind_check;
alter table defects add constraint defects_kind_check check (kind in ('check', 'production', 'defect', 'request', 'unmerged_head'));
alter table defects add column unmerged_task text not null default '';
create index defects_carried_unmerged_head on defects (issue, carried_by, head, id)
    where kind = 'unmerged_head' and merged_at is not null and withdrawn_at is null;
