-- A task's passed head that no merged pull request contains is a reason for a next change.
-- The previous release reads the reason as an ordinary defect and keeps the issue open.
--
-- Run the way back with every daemon sharing the database stopped, in recorded migration order.
-- The previous constraint does not accept these rows, so rollback removes them before restoring
-- that constraint. After roll-forward, the next read of the checks records still-unmerged heads.
--
-- begin;
-- delete from defects where kind = 'unmerged_head';
-- alter table defects drop constraint if exists defects_kind_check;
-- alter table defects add constraint defects_kind_check check (kind in ('check', 'production', 'defect', 'request'));
-- delete from schema_version where version = 20261221082430;
-- commit;
alter table defects drop constraint defects_kind_check;
alter table defects add constraint defects_kind_check check (kind in ('check', 'production', 'defect', 'request', 'unmerged_head'));
