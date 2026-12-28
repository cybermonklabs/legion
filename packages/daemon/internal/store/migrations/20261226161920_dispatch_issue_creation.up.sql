-- Record the creation time observed in Dispatch for admission without a committed rank.
-- Existing rows obtain their creation time from the next Dispatch listing or issue read.
--
-- The way back discards the copied creation times. Dispatch retains the source times.
--
-- alter table dispatch_issues drop column created_at;
-- delete from schema_version where version = 20261226161920;

set local lock_timeout = '500ms';

alter table dispatch_issues add column created_at timestamptz;
