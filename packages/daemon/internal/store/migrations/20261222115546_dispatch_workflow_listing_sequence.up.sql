-- The highest sequence of a Dispatch summary sent to the workflow's listing reconcile. It can
-- still be waiting for application when the consumer is behind. A move leaves the issue in its
-- tree until its workflow record takes that sequence or a later one. The ordinary mirror sequence
-- is not this fence: a periodic read can advance it on a comment or an ask with no issue fact due.
--
-- Zero means no listing has staged a summary for the workflow. The first listing after boot
-- supplies fresh sequences. The release before this one does not read or write the new column.
-- To roll back, stop every daemon sharing the database, then run the block below. On roll-forward
-- the first listing supplies the sequences again.
--
-- begin;
-- alter table dispatch_issues drop column if exists workflow_listing_seq;
-- delete from schema_version where version = 20261222115546;
-- commit;

alter table dispatch_issues add column workflow_listing_seq bigint not null default 0;
