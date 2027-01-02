-- 20270101235627_issue_links_seq.up.sql
--
-- The issue's links_seq is the revision of the Dispatch row whose links were recorded.
-- links_owed_seq is the highest revision whose links the daemon knows to read.
-- In processed_events, link_freed_seq orders a freed key against outstanding Dispatch reads.
-- A free marker uses the source pull-request-link-freed and the normalized repository and
-- pull-request number as its event ID.
--
-- The previous release names only the columns of issues and processed_events that it
-- writes. It reads processed_events by source and never reads pull-request-link-freed.
-- Its table census includes processed_events.
--
-- The way back runs with every daemon stopped. It removes only the free markers and
-- the added columns. The issue links and all other event receipts stay in place.
--
-- begin;
-- delete from processed_events where source = 'pull-request-link-freed';
-- alter table processed_events drop column if exists link_freed_seq;
-- alter table issues drop column if exists links_owed_seq;
-- alter table issues drop column if exists links_seq;
-- delete from schema_version where version = 20270101235627;
-- commit;
alter table issues add column links_seq bigint not null default 0 check (links_seq >= 0),
    add column links_owed_seq bigint not null default 0 check (links_owed_seq >= 0);
alter table processed_events add column link_freed_seq bigint;
